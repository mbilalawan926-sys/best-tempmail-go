package tempmail

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Limits on the message listing, enforced by the server.
const (
	MaxListLimit  = 200
	MaxListOffset = 5000
)

// ListOptions filters and pages a message listing. The zero value asks for the
// server's defaults, which are 100 messages from offset 0 with no filtering.
//
// Every field is optional and they combine, so you can ask for the second page
// of messages from one sender that arrived today and mention a word in the body.
// The filtering happens on the server, so a busy inbox does not have to be
// downloaded and sifted locally.
type ListOptions struct {
	// Limit is the page size, up to MaxListLimit. Zero means the server
	// default of 100.
	Limit int

	// Offset is how many messages to skip, up to MaxListOffset.
	Offset int

	// From matches the sender, as a case-insensitive substring.
	From string

	// Subject matches the subject, as a case-insensitive substring.
	Subject string

	// Query is a full-text search across the sender, the subject and the
	// decoded body. Text inside script and style blocks is ignored, so a
	// tracking script cannot produce a match.
	Query string

	// Since and Until bound the message Date header. A message whose Date
	// cannot be parsed is excluded from a dated search rather than assumed to
	// be in range.
	Since time.Time
	Until time.Time

	// HasAttachments filters on whether a message has attachments. Nil means
	// do not filter, which is different from pointing at false.
	HasAttachments *bool

	// To matches the To address, e.g. "+signup" for plus-addressed mail.
	To string
	// Body matches the decoded body text.
	Body string
	// ExcludeFrom and ExcludeSubject drop messages whose sender or subject
	// contains the text.
	ExcludeFrom    string
	ExcludeSubject string
	// AttachmentName and AttachmentType match an attachment's file name, or
	// its extension or MIME type ("pdf").
	AttachmentName string
	AttachmentType string
	// HasCode and HasLink filter on whether a verification code or a
	// call-to-action link was found. Nil means do not filter.
	HasCode *bool
	HasLink *bool
	// Order is "newest" (the default) or "oldest".
	Order string
}

func (o *ListOptions) values() (url.Values, error) {
	v := url.Values{}
	if o == nil {
		return v, nil
	}
	if o.Limit != 0 {
		if o.Limit < 1 || o.Limit > MaxListLimit {
			return nil, fmt.Errorf("best-tempmail: Limit must be between 1 and %d, got %d", MaxListLimit, o.Limit)
		}
		v.Set("limit", strconv.Itoa(o.Limit))
	}
	if o.Offset != 0 {
		if o.Offset < 0 || o.Offset > MaxListOffset {
			return nil, fmt.Errorf("best-tempmail: Offset must be between 0 and %d, got %d", MaxListOffset, o.Offset)
		}
		v.Set("offset", strconv.Itoa(o.Offset))
	}
	if o.From != "" {
		v.Set("from", o.From)
	}
	if o.Subject != "" {
		v.Set("subject", o.Subject)
	}
	if o.Query != "" {
		v.Set("q", o.Query)
	}
	if !o.Since.IsZero() {
		v.Set("since", o.Since.UTC().Format(time.RFC3339))
	}
	if !o.Until.IsZero() {
		v.Set("until", o.Until.UTC().Format(time.RFC3339))
	}
	if o.HasAttachments != nil {
		v.Set("has_attachments", strconv.FormatBool(*o.HasAttachments))
	}
	for _, f := range [][2]string{
		{"to", o.To}, {"body", o.Body}, {"exclude_from", o.ExcludeFrom},
		{"exclude_subject", o.ExcludeSubject}, {"attachment_name", o.AttachmentName},
		{"attachment_type", o.AttachmentType},
	} {
		if f[1] != "" {
			v.Set(f[0], f[1])
		}
	}
	if o.HasCode != nil {
		v.Set("has_code", strconv.FormatBool(*o.HasCode))
	}
	if o.HasLink != nil {
		v.Set("has_link", strconv.FormatBool(*o.HasLink))
	}
	if o.Order != "" {
		if o.Order != "newest" && o.Order != "oldest" {
			return nil, fmt.Errorf("best-tempmail: Order must be \"newest\" or \"oldest\", got %q", o.Order)
		}
		v.Set("order", o.Order)
	}
	return v, nil
}

// filtering reports whether these options narrow the result at all, as opposed
// to only paging it. The Wait helpers need to know, because the long-poll
// endpoint cannot filter.
func (o *ListOptions) filtering() bool {
	if o == nil {
		return false
	}
	return o.From != "" || o.Subject != "" || o.Query != "" ||
		!o.Since.IsZero() || !o.Until.IsZero() || o.HasAttachments != nil ||
		o.To != "" || o.Body != "" || o.ExcludeFrom != "" || o.ExcludeSubject != "" ||
		o.AttachmentName != "" || o.AttachmentType != "" || o.HasCode != nil || o.HasLink != nil
}

// Messages lists the messages in an inbox as summaries, without bodies. Pass nil
// options for the server's defaults.
func (c *Client) Messages(ctx context.Context, address string, opts *ListOptions) (*MessageList, error) {
	v, err := opts.values()
	if err != nil {
		return nil, err
	}
	path := "/inboxes/" + escape(address) + "/messages"
	if len(v) > 0 {
		path += "?" + v.Encode()
	}
	var out MessageList
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Message reads one full message, body included.
//
// It is scoped to the inbox deliberately: you need both the address and the
// message ID, so knowing an ID alone grants nothing.
func (c *Client) Message(ctx context.Context, address, id string) (*Message, error) {
	var out struct {
		Message Message `json:"message"`
	}
	path := "/inboxes/" + escape(address) + "/messages/" + url.PathEscape(id)
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out.Message, nil
}

// AttachmentFile is a downloaded attachment. Close it when done.
type AttachmentFile struct {
	io.ReadCloser

	// Filename comes from the Content-Disposition header, and is empty if the
	// server did not supply one.
	Filename string

	// ContentType comes from the Content-Type header.
	ContentType string
}

// Attachment downloads an attachment's bytes by index.
//
// Prefer DownloadAttachment when you already have the metadata, since it checks
// the plan first and gives a clearer error than a bare 402.
//
// Attachments are addressed by index rather than by an id. Requires a Pro plan;
// metadata is visible on every plan.
//
// Files above 4 MB return 413, though in practice nothing reaches that: the mail
// server accepts messages up to 5 MB and base64 inflates binary data by roughly
// a third.
func (c *Client) Attachment(ctx context.Context, address, id string, index int) (*AttachmentFile, error) {
	if index < 0 {
		return nil, fmt.Errorf("best-tempmail: attachment index must not be negative, got %d", index)
	}
	path := fmt.Sprintf("/inboxes/%s/messages/%s/attachments/%d", escape(address), url.PathEscape(id), index)
	res, err := c.request(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}

	file := &AttachmentFile{
		ReadCloser:  res.Body,
		ContentType: res.Header.Get("Content-Type"),
	}
	if cd := res.Header.Get("Content-Disposition"); cd != "" {
		if _, params, err := mime.ParseMediaType(cd); err == nil {
			file.Filename = params["filename"]
		}
	}
	return file, nil
}

// DownloadAttachment downloads the bytes for an attachment you already have the
// metadata for, taking its Index and checking its plan first.
//
//	msg, err := client.Message(ctx, address, id)
//	for _, att := range msg.Attachments {
//	    file, err := client.DownloadAttachment(ctx, address, msg.ID, att)
//	    ...
//	}
//
// When the attachment is not downloadable on the current plan this fails before
// making a request, naming the plan required. A 402 from the server says the
// same thing, but only after a round trip and without saying which attachment it
// was about.
func (c *Client) DownloadAttachment(ctx context.Context, address, messageID string, att Attachment) (*AttachmentFile, error) {
	if !att.Downloadable {
		plan := att.RequiresPlan
		if plan == "" {
			plan = "a higher"
		}
		return nil, fmt.Errorf("best-tempmail: %q is not downloadable on this plan (needs %s)", att.Filename, plan)
	}
	return c.Attachment(ctx, address, messageID, att.Index)
}

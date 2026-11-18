package tempmail

import (
	"context"
	"net/http"
	"net/url"
)

// OTP extracts the verification code from a message, so you do not have to write
// a parser for every sender's format.
//
// Candidates are scored on the words around them, their length and their
// position. Requires a paid plan.
//
// When nothing scores highly enough, OTP.Code is empty and Confidence is
// ConfidenceNone rather than a guess being returned.
func (c *Client) OTP(ctx context.Context, address, id string) (*OTP, error) {
	var out OTP
	path := "/inboxes/" + escape(address) + "/messages/" + url.PathEscape(id) + "/otp"
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Links extracts every link in a message and identifies the one it is asking the
// reader to click. Requires a paid plan.
//
// This is the counterpart to OTP for emails that want a click rather than a
// code. Links are scored on the wording around them, where they sit in the
// message, and whether the URL carries something that looks like a one-time
// token. Each is typed, so unsubscribe, social, legal, tracking and
// view-in-browser links are labelled instead of competing to be the answer.
func (c *Client) Links(ctx context.Context, address, id string) (*Links, error) {
	var out Links
	path := "/inboxes/" + escape(address) + "/messages/" + url.PathEscape(id) + "/links"
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ActionLinks returns only the links typed as the call to action, highest score
// first as the server ordered them. Useful when a message carries more than one
// and you want to choose rather than take ActionURL.
func (l *Links) ActionLinks() []Link {
	var out []Link
	for _, link := range l.Links {
		if link.Type == LinkAction {
			out = append(out, link)
		}
	}
	return out
}

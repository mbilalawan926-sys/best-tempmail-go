package tempmail

import (
	"context"
	"errors"
	"fmt"
	"net/http"
)

// CreateInboxRequest customises a new inbox. Every field is optional: a nil
// request, or a zero-valued one, gets a random address on a random domain with
// the plan's default lifetime.
type CreateInboxRequest struct {
	// Username is the local part, before the @. Leave empty for a random one.
	//
	// A guessable username is worth thinking about. An inbox created with a key
	// is private to that key, so it is safe, but a keyless inbox called
	// something like signup-test is readable by anyone who guesses it.
	Username string `json:"username,omitempty"`

	// Domain restricts the inbox to one domain. Fetch the current list with
	// Domains rather than hardcoding, since the list changes.
	Domain string `json:"domain,omitempty"`

	// LifetimeMinutes is how long the inbox should live, capped by the plan:
	// 2 hours on Free, 7 days on Founders and Developer, 30 days on Pro.
	//
	// Asking for longer than the plan allows does not fail. The inbox is
	// created at the maximum and Inbox.Note explains that it was clamped.
	LifetimeMinutes int `json:"lifetime_minutes,omitempty"`
}

// CreateInbox creates one inbox.
func (c *Client) CreateInbox(ctx context.Context, req *CreateInboxRequest) (*Inbox, error) {
	var body any
	if req != nil && (req.Username != "" || req.Domain != "" || req.LifetimeMinutes != 0) {
		body = req
	}
	var out Inbox
	if err := c.do(ctx, http.MethodPost, "/inboxes", body, &out); err != nil {
		return nil, err
	}
	if out.Address == "" {
		return nil, errors.New("best-tempmail: inbox created but the response carried no address")
	}
	return &out, nil
}

// MaxBulkInboxes is the most inboxes one BulkCreateInboxes call may ask for.
const MaxBulkInboxes = 50

// BulkCreateRequest asks for several inboxes at once.
type BulkCreateRequest struct {
	// Count is required, from 1 to MaxBulkInboxes.
	Count int `json:"count"`

	// Domain puts the whole batch on one domain. Leaving it empty spreads them
	// across the available domains, which is usually preferable: fifty signups
	// from a single domain within a minute looks like one bulk sender to
	// whatever is being signed up to.
	Domain string `json:"domain,omitempty"`

	// LifetimeMinutes applies to every inbox in the batch, capped by the plan.
	LifetimeMinutes int `json:"lifetime_minutes,omitempty"`
}

// BulkCreateInboxes creates up to MaxBulkInboxes inboxes in one call, for a test
// suite that runs in parallel and wants an address per worker.
//
// Requires a paid plan. Each inbox costs one request of quota, reported back as
// BulkResult.QuotaCharged. A username cannot be set here, since a batch cannot
// share one prefix.
func (c *Client) BulkCreateInboxes(ctx context.Context, req *BulkCreateRequest) (*BulkResult, error) {
	if req == nil {
		return nil, errors.New("best-tempmail: BulkCreateInboxes needs a request with a Count")
	}
	if req.Count < 1 || req.Count > MaxBulkInboxes {
		return nil, fmt.Errorf("best-tempmail: Count must be between 1 and %d, got %d", MaxBulkInboxes, req.Count)
	}
	var out BulkResult
	if err := c.do(ctx, http.MethodPost, "/inboxes/bulk", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Inbox returns an inbox's metadata.
func (c *Client) Inbox(ctx context.Context, address string) (*InboxInfo, error) {
	var out InboxInfo
	if err := c.do(ctx, http.MethodGet, "/inboxes/"+escape(address), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteInbox deletes an inbox and its messages.
//
// Deleting an inbox that has already expired or been deleted is not an error, so
// this is safe to call from a deferred cleanup without guarding it. Anything
// that would turn a passing test red for tidying up after itself is a bad
// trade.
func (c *Client) DeleteInbox(ctx context.Context, address string) error {
	err := c.do(ctx, http.MethodDelete, "/inboxes/"+escape(address), nil, nil)
	if err != nil && IsNotFound(err) {
		return nil
	}
	return err
}

// NewTestInbox creates an inbox and returns it with a cleanup function, for the
// common shape of a Go test:
//
//	inbox, cleanup, err := client.NewTestInbox(ctx)
//	if err != nil {
//		t.Fatal(err)
//	}
//	defer cleanup()
//
// The cleanup function deletes the inbox and ignores any error, since a failure
// to tidy up should not mask the test's own result. It uses context.Background
// rather than ctx, so it still runs when ctx has been cancelled, which is
// exactly the case where cleanup matters.
func (c *Client) NewTestInbox(ctx context.Context, opts ...*CreateInboxRequest) (*Inbox, func(), error) {
	var req *CreateInboxRequest
	if len(opts) > 0 {
		req = opts[0]
	}
	inbox, err := c.CreateInbox(ctx, req)
	if err != nil {
		return nil, func() {}, err
	}
	return inbox, func() {
		_ = c.DeleteInbox(context.Background(), inbox.Address)
	}, nil
}

// Domains lists the domains inboxes can be created on. Fetch this instead of
// hardcoding: the list changes, and fetching keeps working when it does.
func (c *Client) Domains(ctx context.Context) ([]string, error) {
	var out struct {
		Domains []string `json:"domains"`
	}
	if err := c.do(ctx, http.MethodGet, "/domains", nil, &out); err != nil {
		return nil, err
	}
	return out.Domains, nil
}

package tempmail

import (
	"context"
	"net/http"
)

// Usage returns the caller's plan, remaining quota and subscription.
//
// This works without an API key, which is the point of it. A keyless call
// reports the free tier including InboxesCreatedToday against the 3-per-day cap.
// With a key it adds LifetimeRequests, Key and Subscription.
//
// Worth reading inside a long test run: check Hourly.Remaining and slow down
// before hitting the limit rather than handling the 429 afterwards.
func (c *Client) Usage(ctx context.Context) (*Usage, error) {
	var out Usage
	if err := c.do(ctx, http.MethodGet, "/usage", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Stats returns service-wide statistics and the current domain list.
func (c *Client) Stats(ctx context.Context) (*Stats, error) {
	var out Stats
	if err := c.do(ctx, http.MethodGet, "/stats", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Health is a lightweight connectivity check.
func (c *Client) Health(ctx context.Context) (*Health, error) {
	var out Health
	if err := c.do(ctx, http.MethodGet, "/health", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

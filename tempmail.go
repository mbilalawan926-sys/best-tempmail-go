// Package tempmail is the Go client for the best-tempmail disposable email API.
//
// It creates throwaway inboxes that receive real email at real public addresses,
// waits for a message to arrive, and pulls the verification code or the link to
// click out of it. The intended use is an automated test that has to get through
// an email verification step.
//
// A minimal signup test:
//
//	client := tempmail.New(tempmail.WithAPIKey(os.Getenv("BTM_API_KEY")))
//
//	inbox, cleanup, err := client.NewTestInbox(ctx)
//	if err != nil {
//		t.Fatal(err)
//	}
//	defer cleanup()
//
//	signUp(inbox.Address)
//
//	otp, err := client.WaitForOTP(ctx, inbox.Address, nil)
//	if err != nil {
//		t.Fatal(err)
//	}
//	submitCode(otp.Code)
//
// The package has no dependencies outside the standard library.
package tempmail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DefaultBaseURL is the production API. Override it with WithBaseURL only for
// testing against a mock.
const DefaultBaseURL = "https://api.best-tempmail.com/v1"

// Version is this client's version, sent as part of the User-Agent so that
// server-side logs can tell SDK traffic apart from hand-rolled calls.
const Version = "0.1.0"

// Client talks to the best-tempmail API. Create one with New and share it: it is
// safe for concurrent use, and reusing it reuses the underlying HTTP
// connections.
type Client struct {
	apiKey  string
	baseURL string
	http    *http.Client
}

// Option configures a Client.
type Option func(*Client)

// WithAPIKey sets the key sent in the x-api-key header.
//
// Without a key the free tier applies: 3 inboxes per day per IP, and the OTP and
// link endpoints return 402. On shared infrastructure such as a CI runner that
// per-IP quota is usually spent by someone else before your job starts, so pass
// a key from the environment rather than hardcoding one.
func WithAPIKey(key string) Option {
	return func(c *Client) { c.apiKey = key }
}

// WithBaseURL points the client at a different host. Any trailing slash is
// removed.
func WithBaseURL(raw string) Option {
	return func(c *Client) { c.baseURL = strings.TrimRight(raw, "/") }
}

// WithHTTPClient supplies the http.Client used for every request.
//
// If you set a Timeout on it, keep that timeout above the longest wait you
// intend to make. A long poll holds the connection open for up to 55 seconds,
// and an http.Client timeout of 30 would cut it off mid-wait and look like a
// network fault.
func WithHTTPClient(h *http.Client) Option {
	return func(c *Client) { c.http = h }
}

// New returns a Client. With no options it uses the production API, no API key,
// and an http.Client whose timeout leaves room for a full long poll.
func New(opts ...Option) *Client {
	c := &Client{
		baseURL: DefaultBaseURL,
		http:    &http.Client{Timeout: 90 * time.Second},
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

/* ------------------------------------------------------------------ errors */

// APIError is returned for any response outside the 2xx range. Inspect it with
// errors.As, or use the IsNotFound, IsRateLimited, IsPaymentRequired and
// IsUnauthorized helpers.
type APIError struct {
	// StatusCode is the HTTP status.
	StatusCode int
	// Message is the server's explanation, or the start of the raw body when
	// the response was not JSON.
	Message string
	// RequestID identifies this call in the server's logs. Quote it in a
	// support request.
	RequestID string
	// Upgrade is a link to pricing, present when the plan is the reason for
	// the refusal.
	Upgrade string
	// RetryAfter is the server's own advice on when to try again. Zero when it
	// did not say.
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "best-tempmail: %d", e.StatusCode)
	if e.Message != "" {
		fmt.Fprintf(&b, ": %s", e.Message)
	}
	if e.RetryAfter > 0 {
		fmt.Fprintf(&b, " (retry after %s)", e.RetryAfter)
	}
	if e.Upgrade != "" {
		fmt.Fprintf(&b, " (see %s)", e.Upgrade)
	}
	if e.RequestID != "" {
		fmt.Fprintf(&b, " [request %s]", e.RequestID)
	}
	return b.String()
}

func statusIs(err error, code int) bool {
	var e *APIError
	return errors.As(err, &e) && e.StatusCode == code
}

// IsNotFound reports whether the inbox or message does not exist, or has
// expired, or belongs to a different API key.
//
// That last case is deliberate on the server's part: an inbox created with a key
// is private to that key, and a request from anyone else gets 404 rather than
// 403, because a 403 would confirm the address exists and let someone probe for
// live addresses.
func IsNotFound(err error) bool { return statusIs(err, http.StatusNotFound) }

// IsRateLimited reports whether the hourly quota, the burst limit or the
// concurrent-wait limit was exceeded. Check APIError.RetryAfter before retrying.
func IsRateLimited(err error) bool { return statusIs(err, http.StatusTooManyRequests) }

// IsPaymentRequired reports whether the plan does not include this capability.
// Retrying will not help; the APIError's Upgrade field links to pricing.
func IsPaymentRequired(err error) bool { return statusIs(err, http.StatusPaymentRequired) }

// IsUnauthorized reports whether the API key was rejected as invalid or
// inactive.
func IsUnauthorized(err error) bool { return statusIs(err, http.StatusUnauthorized) }

// ErrNoMessage is returned by the Wait helpers when the timeout expires with
// nothing matching. Test with errors.Is.
//
// It is an error rather than a nil result on purpose. In a test, no email
// arriving is a failure, and returning a nil message with a nil error invites
// the caller to carry on and dereference it.
var ErrNoMessage = errors.New("best-tempmail: no matching message arrived before the timeout")

/* --------------------------------------------------------------- transport */

type errorBody struct {
	Error     string `json:"error"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
	Upgrade   string `json:"upgrade"`
}

// do performs a request and decodes a successful JSON body into out. A nil out
// discards the body.
func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	res, err := c.request(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	if out == nil {
		_, _ = io.Copy(io.Discard, res.Body)
		return nil
	}
	if err := json.NewDecoder(res.Body).Decode(out); err != nil {
		return fmt.Errorf("best-tempmail: decoding %s %s: %w", method, path, err)
	}
	return nil
}

// request performs a request and hands back the whole response on success, with
// its body unread and the caller responsible for closing it. Used directly for
// attachments, which are bytes rather than JSON and whose filename arrives in a
// header.
func (c *Client) request(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("best-tempmail: encoding request: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return nil, fmt.Errorf("best-tempmail: building request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "best-tempmail-go/"+Version)
	if c.apiKey != "" {
		req.Header.Set("x-api-key", c.apiKey)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	res, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("best-tempmail: %s %s: %w", method, path, err)
	}

	if res.StatusCode < 200 || res.StatusCode > 299 {
		defer res.Body.Close()
		return nil, parseError(res)
	}
	return res, nil
}

func parseError(res *http.Response) *APIError {
	apiErr := &APIError{StatusCode: res.StatusCode}

	// Read a bounded amount: an error body should be small, and a
	// misconfigured proxy can return a very large HTML page.
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))

	var parsed errorBody
	if json.Unmarshal(raw, &parsed) == nil {
		switch {
		case parsed.Error != "":
			apiErr.Message = parsed.Error
		case parsed.Message != "":
			apiErr.Message = parsed.Message
		}
		apiErr.RequestID = parsed.RequestID
		apiErr.Upgrade = parsed.Upgrade
	}
	if apiErr.Message == "" {
		apiErr.Message = strings.TrimSpace(string(raw))
		if len(apiErr.Message) > 200 {
			apiErr.Message = apiErr.Message[:200] + "..."
		}
	}
	if apiErr.RequestID == "" {
		apiErr.RequestID = res.Header.Get("X-Request-ID")
	}
	if v := res.Header.Get("Retry-After"); v != "" {
		if secs, err := strconv.Atoi(v); err == nil && secs >= 0 {
			apiErr.RetryAfter = time.Duration(secs) * time.Second
		}
	}
	return apiErr
}

/* ------------------------------------------------------------- timestamps */

// Timestamp wraps time.Time to cope with the two formats this API uses.
//
// Message dates arrive as RFC 3339 ("2026-07-04T20:01:00.000Z"). Inbox
// created_at and expires_at arrive as "2026-11-17 14:03:38", with a space and no
// zone. The second form is UTC, which is verified rather than assumed: an inbox
// created at 19:03:38 Pakistan time, UTC+05:00, reported 14:03:38.
type Timestamp struct {
	time.Time
}

const spaceLayout = "2006-01-02 15:04:05"

// UnmarshalJSON accepts either format, and treats JSON null or an empty string
// as the zero time rather than an error.
func (t *Timestamp) UnmarshalJSON(data []byte) error {
	s := strings.Trim(string(data), `"`)
	if s == "" || s == "null" {
		t.Time = time.Time{}
		return nil
	}
	if parsed, err := time.Parse(time.RFC3339, s); err == nil {
		t.Time = parsed
		return nil
	}
	parsed, err := time.Parse(spaceLayout, s)
	if err != nil {
		return fmt.Errorf("best-tempmail: cannot parse time %q", s)
	}
	t.Time = parsed.UTC()
	return nil
}

// MarshalJSON writes RFC 3339, or null for the zero time.
func (t Timestamp) MarshalJSON() ([]byte, error) {
	if t.IsZero() {
		return []byte("null"), nil
	}
	return json.Marshal(t.Format(time.RFC3339))
}

/* ---------------------------------------------------------------- helpers */

// escape encodes an address for use in a path. Addresses contain @ and may
// contain +, both of which need escaping.
func escape(address string) string { return url.PathEscape(address) }

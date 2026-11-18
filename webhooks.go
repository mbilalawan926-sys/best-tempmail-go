package tempmail

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Header names carried by every webhook delivery.
const (
	SignatureHeader = "X-BTM-Signature"
	TimestampHeader = "X-BTM-Timestamp"
)

// DefaultWebhookTolerance is how far a delivery's timestamp may be from now
// before ParseWebhook rejects it as a replay.
const DefaultWebhookTolerance = 5 * time.Minute

// ErrInvalidSignature is returned when a webhook delivery fails verification.
// Treat it as hostile input, not as a bug: without this check anyone who learns
// your webhook URL could feed your application verification codes of their
// choosing.
var ErrInvalidSignature = errors.New("best-tempmail: webhook signature does not match")

// WebhookRegistration is the result of registering a URL.
type WebhookRegistration struct {
	URL string `json:"url"`

	// Secret signs every delivery and is shown exactly once. Store it now.
	// Registering again replaces the URL and issues a new secret, which is how
	// you rotate it.
	Secret string `json:"secret"`
	Note   string `json:"note"`
}

// WebhookStatus is the current registration plus recent delivery attempts.
type WebhookStatus struct {
	Webhook          *WebhookInfo      `json:"webhook"`
	RecentDeliveries []WebhookDelivery `json:"recent_deliveries"`
}

// WebhookInfo describes the registered webhook.
type WebhookInfo struct {
	URL    string `json:"url"`
	Status string `json:"status"`

	// ConsecutiveFailures drives automatic disabling. Failed deliveries are
	// retried three times with growing gaps, and after repeated failures
	// across many messages the webhook is disabled. Registering again
	// re-enables it.
	ConsecutiveFailures int `json:"consecutive_failures"`
}

// WebhookDelivery is one delivery attempt, for debugging your own endpoint
// without having to ask what the server saw.
type WebhookDelivery struct {
	Attempt    int    `json:"attempt"`
	StatusCode int    `json:"status_code"`
	Error      string `json:"error"`
}

// WebhookEvent is the payload posted to your URL.
type WebhookEvent struct {
	Event     string         `json:"event"`
	Timestamp int64          `json:"timestamp"`
	Address   string         `json:"address"`
	Message   MessageSummary `json:"message"`
}

// Time returns the event timestamp as a time.Time.
func (e *WebhookEvent) Time() time.Time { return time.Unix(e.Timestamp, 0).UTC() }

// RegisterWebhook registers a URL to receive mail as it arrives, instead of
// asking for it. Requires a paid plan.
//
// One URL per key: registering again replaces the previous one and issues a new
// signing secret. The URL must use https and point at a public host, since
// otherwise this endpoint could be used to make the API's own servers call their
// internal services.
func (c *Client) RegisterWebhook(ctx context.Context, url string) (*WebhookRegistration, error) {
	body := struct {
		URL string `json:"url"`
	}{URL: url}
	var out WebhookRegistration
	if err := c.do(ctx, http.MethodPost, "/webhooks", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Webhook returns the current registration and recent delivery attempts.
// Requires a paid plan.
func (c *Client) Webhook(ctx context.Context) (*WebhookStatus, error) {
	var out WebhookStatus
	if err := c.do(ctx, http.MethodGet, "/webhooks", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteWebhook stops deliveries. Requires a paid plan. Deleting when none is
// registered is not treated as an error.
func (c *Client) DeleteWebhook(ctx context.Context) error {
	err := c.do(ctx, http.MethodDelete, "/webhooks", nil, nil)
	if err != nil && IsNotFound(err) {
		return nil
	}
	return err
}

// ParseWebhook verifies a delivery's signature and decodes its payload, using
// DefaultWebhookTolerance.
//
// body MUST be the raw bytes as received. Re-serialising a parsed object changes
// the bytes, and the signature will then never match no matter how correct
// everything else is. In an http.Handler that means reading the body yourself
// before anything else touches it:
//
//	body, err := io.ReadAll(r.Body)
//	if err != nil {
//		http.Error(w, "cannot read body", http.StatusBadRequest)
//		return
//	}
//	event, err := tempmail.ParseWebhook(secret, r.Header, body)
//	if err != nil {
//		http.Error(w, "rejected", http.StatusBadRequest)
//		return
//	}
func ParseWebhook(secret string, header http.Header, body []byte) (*WebhookEvent, error) {
	return ParseWebhookWithTolerance(secret, header, body, DefaultWebhookTolerance)
}

// ParseWebhookWithTolerance is ParseWebhook with a custom replay window. Pass a
// tolerance of zero or less to skip the timestamp check entirely, which is
// occasionally useful when replaying a captured delivery in a test but should
// never be done in production.
func ParseWebhookWithTolerance(secret string, header http.Header, body []byte, tolerance time.Duration) (*WebhookEvent, error) {
	if secret == "" {
		return nil, errors.New("best-tempmail: a signing secret is required to verify a webhook")
	}

	timestamp := header.Get(TimestampHeader)
	signature := header.Get(SignatureHeader)
	if timestamp == "" || signature == "" {
		return nil, fmt.Errorf("%w: missing %s or %s", ErrInvalidSignature, TimestampHeader, SignatureHeader)
	}

	// The header is "v1,<base64>". Accept a bare base64 value too, so a future
	// version prefix or its absence does not break verification outright.
	provided := signature
	if parts := strings.SplitN(signature, ",", 2); len(parts) == 2 {
		provided = parts[1]
	}

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	expected := base64.StdEncoding.EncodeToString(mac.Sum(nil))

	// Constant-time comparison, so the time taken to reject cannot be used to
	// work out how much of a guessed signature was correct.
	if !hmac.Equal([]byte(expected), []byte(provided)) {
		return nil, ErrInvalidSignature
	}

	if tolerance > 0 {
		secs, err := strconv.ParseInt(timestamp, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%w: timestamp %q is not a unix time", ErrInvalidSignature, timestamp)
		}
		age := time.Since(time.Unix(secs, 0))
		if age < 0 {
			age = -age
		}
		if age > tolerance {
			return nil, fmt.Errorf("%w: timestamp is %s away from now, outside the %s tolerance", ErrInvalidSignature, age.Round(time.Second), tolerance)
		}
	}

	var event WebhookEvent
	if err := json.Unmarshal(body, &event); err != nil {
		return nil, fmt.Errorf("best-tempmail: webhook signature verified but the payload would not decode: %w", err)
	}
	return &event, nil
}

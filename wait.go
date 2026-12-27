package tempmail

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"
)

const (
	// DefaultWaitTimeout is how long the Wait helpers wait when WaitOptions
	// does not say.
	DefaultWaitTimeout = 60 * time.Second

	// maxServerWait is the longest single long poll to ask for. The server
	// caps a wait at 55 seconds, so staying under that leaves room rather than
	// asking for more than it will give.
	maxServerWait = 50 * time.Second

	// filteredPollInterval is the gap between polls when a filter is set and
	// the long-poll endpoint therefore cannot be used.
	filteredPollInterval = 2 * time.Second

	// defaultBackoff is how long a wait pauses on a 429 that carries no
	// Retry-After; maxBackoff is the longest Retry-After treated as "busy,
	// try again in a moment". Anything longer is a real limit and is returned.
	defaultBackoff = 5 * time.Second
	maxBackoff     = 30 * time.Second
)

// WaitOptions configures the Wait helpers.
type WaitOptions struct {
	// Timeout is the total time to wait, across however many requests that
	// takes. Zero means DefaultWaitTimeout.
	Timeout time.Duration

	// From, Subject and Query narrow which message counts as the one being
	// waited for, matching the same fields on ListOptions.
	//
	// Setting any of them matters more than it looks. Without a filter the
	// first message to arrive wins, and in a real signup a welcome email often
	// beats the verification email by a second, so an unfiltered wait hands
	// back the wrong message and the test fails somewhere far from the cause.
	From    string
	Subject string
	Query   string

	// The same optional filters as on ListOptions.
	To             string
	Body           string
	ExcludeFrom    string
	ExcludeSubject string
	AttachmentName string
	AttachmentType string
	HasAttachments *bool
	HasCode        *bool
	HasLink        *bool
}

func (o *WaitOptions) timeout() time.Duration {
	if o != nil && o.Timeout > 0 {
		return o.Timeout
	}
	return DefaultWaitTimeout
}

func (o *WaitOptions) list() *ListOptions {
	l := &ListOptions{Limit: 1}
	if o != nil {
		l.From = o.From
		l.Subject = o.Subject
		l.Query = o.Query
		l.To = o.To
		l.Body = o.Body
		l.ExcludeFrom = o.ExcludeFrom
		l.ExcludeSubject = o.ExcludeSubject
		l.AttachmentName = o.AttachmentName
		l.AttachmentType = o.AttachmentType
		l.HasAttachments = o.HasAttachments
		l.HasCode = o.HasCode
		l.HasLink = o.HasLink
	}
	return l
}

// WaitForMessage waits for a message to be in the inbox and returns its summary.
// It returns ErrNoMessage if the timeout expires with nothing matching.
//
// It checks what is already in the inbox before it starts waiting, and that
// ordering is the whole point of this method.
//
// The long-poll endpoint signals mail ARRIVING. A message that landed before the
// call started is invisible to it, and in automated testing that is the common
// case rather than the edge case: you create the inbox, trigger the signup, and
// the email frequently wins the race against your next line of code. A wait that
// only long-polls then blocks for its full timeout while the message it wants is
// already sitting there.
//
// This is not hypothetical. The GitHub Action for this API shipped with 21
// passing tests and failed on the first real email for exactly this reason,
// because its mock returned a message from the long poll whenever asked and so
// could not express the difference.
//
// Two strategies, chosen by whether a filter is set:
//
//   - No filter: the long-poll endpoint, which returns as soon as mail lands and
//     costs one request however long it waits.
//   - With a filter: the message listing, polled, because the long poll cannot
//     filter and would return on the first message to arrive whether or not it
//     is the one wanted.
func (c *Client) WaitForMessage(ctx context.Context, address string, opts *WaitOptions) (*MessageSummary, error) {
	list := opts.list()
	deadline := time.Now().Add(opts.timeout())

	// busy reports whether err is a short 429 (too many waits open on one key,
	// normal when tests run in parallel) and, if so, pauses for its
	// Retry-After so the caller can go round again. Longer limits are real and
	// are returned unchanged.
	busy := func(err error) (bool, error) {
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusTooManyRequests {
			return false, err
		}
		pause := apiErr.RetryAfter
		if pause <= 0 {
			pause = defaultBackoff
		}
		if pause > maxBackoff {
			return false, err
		}
		if err := sleepCtx(ctx, minDuration(pause, time.Until(deadline))); err != nil {
			return false, err
		}
		return true, nil
	}

	// What is already there, before waiting for anything new.
	existing, err := c.Messages(ctx, address, list)
	if err != nil {
		if again, err := busy(err); !again {
			return nil, err
		}
	} else if len(existing.Messages) > 0 {
		msg := existing.Messages[0]
		return &msg, nil
	}

	filtered := list.filtering()

	for time.Now().Before(deadline) {
		if filtered {
			if err := sleepCtx(ctx, minDuration(filteredPollInterval, time.Until(deadline))); err != nil {
				return nil, err
			}
			res, err := c.Messages(ctx, address, list)
			if err != nil {
				if again, err := busy(err); again {
					continue
				} else {
					return nil, err
				}
			}
			if len(res.Messages) > 0 {
				msg := res.Messages[0]
				return &msg, nil
			}
			continue
		}

		slice := minDuration(maxServerWait, time.Until(deadline))
		secs := int(slice.Seconds())
		if secs < 1 {
			secs = 1
		}
		msg, err := c.waitOnce(ctx, address, secs)
		if err != nil {
			if again, err := busy(err); again {
				continue
			} else {
				return nil, err
			}
		}
		if msg != nil {
			return msg, nil
		}
	}

	return nil, fmt.Errorf("waiting for mail to %s: %w", address, ErrNoMessage)
}

// Wait is the long-poll endpoint on its own: it holds one connection open until
// mail arrives or the timeout expires, and counts as a single request however
// long it waits. It returns ErrNoMessage on timeout.
//
// It does NOT look at mail that arrived before the call, and it cannot filter.
// Prefer WaitForMessage, which handles both. Use this only when you specifically
// want the raw endpoint's behaviour.
//
// The server caps a single wait at 55 seconds and anything longer is clamped.
func (c *Client) Wait(ctx context.Context, address string, timeout time.Duration) (*MessageSummary, error) {
	secs := int(timeout.Seconds())
	if secs < 1 {
		secs = 1
	}
	if secs > 55 {
		secs = 55
	}
	msg, err := c.waitOnce(ctx, address, secs)
	if err != nil {
		return nil, err
	}
	if msg == nil {
		return nil, fmt.Errorf("waiting for mail to %s: %w", address, ErrNoMessage)
	}
	return msg, nil
}

// waitOnce performs one long poll. A nil message with a nil error means the
// server timed out, which is not a failure: it returns 200 with timed_out true
// so the caller can simply go round again.
func (c *Client) waitOnce(ctx context.Context, address string, timeoutSecs int) (*MessageSummary, error) {
	var out struct {
		Message  *MessageSummary `json:"message"`
		TimedOut bool            `json:"timed_out"`
	}
	path := fmt.Sprintf("/inboxes/%s/wait?timeout=%d", escape(address), timeoutSecs)
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	if out.TimedOut {
		return nil, nil
	}
	return out.Message, nil
}

// WaitForOTP waits for a message and extracts its verification code.
//
// Requires a paid plan for the extraction step. If the message arrives but holds
// no recognisable code, the returned OTP has an empty Code and a Confidence of
// ConfidenceNone; that is not an error, because the message did arrive and the
// caller may want to look at Candidates.
func (c *Client) WaitForOTP(ctx context.Context, address string, opts *WaitOptions) (*OTP, error) {
	msg, err := c.WaitForMessage(ctx, address, opts)
	if err != nil {
		return nil, err
	}
	return c.OTP(ctx, address, msg.ID)
}

// WaitForCode waits for a message and returns its verification code as a plain
// string, which is the one-liner most tests want:
//
//	code, err := client.WaitForCode(ctx, inbox.Address, nil)
//
// Unlike WaitForOTP it treats a message with no recognisable code as an error,
// because a caller asking for a bare string has nowhere to put "the mail came
// but there was no code in it" and would otherwise submit an empty string to the
// form under test.
func (c *Client) WaitForCode(ctx context.Context, address string, opts *WaitOptions) (string, error) {
	otp, err := c.WaitForOTP(ctx, address, opts)
	if err != nil {
		return "", err
	}
	if otp.Code == "" {
		return "", fmt.Errorf("best-tempmail: message %s arrived but no verification code could be extracted from it (confidence %q)", otp.MessageID, otp.Confidence)
	}
	return otp.Code, nil
}

// WaitForLink waits for a message and extracts its links, including the one the
// message is asking the reader to click. Requires a paid plan for the extraction
// step.
func (c *Client) WaitForLink(ctx context.Context, address string, opts *WaitOptions) (*Links, error) {
	msg, err := c.WaitForMessage(ctx, address, opts)
	if err != nil {
		return nil, err
	}
	return c.Links(ctx, address, msg.ID)
}

// WaitForActionURL waits for a message and returns the single link it wants
// clicked, as a plain string. It is an error if no link scores highly enough,
// for the same reason as WaitForCode: following the wrong link in a test fails
// in a way that is very hard to trace, so no answer is safer than a guess.
func (c *Client) WaitForActionURL(ctx context.Context, address string, opts *WaitOptions) (string, error) {
	links, err := c.WaitForLink(ctx, address, opts)
	if err != nil {
		return "", err
	}
	if links.ActionURL == "" {
		return "", fmt.Errorf("best-tempmail: message %s arrived but no clear call-to-action link was found in it (confidence %q)", links.MessageID, links.Confidence)
	}
	return links.ActionURL, nil
}

/* ---------------------------------------------------------------- helpers */

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

// sleepCtx waits for d, or returns early if ctx is cancelled. A test that is
// being torn down should stop waiting for email immediately.
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

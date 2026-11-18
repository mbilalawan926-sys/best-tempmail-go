package tempmail_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	tempmail "github.com/mbilalawan926-sys/best-tempmail-go"
)

/* ===========================================================================
 *  The live test.
 *
 *  Everything in tempmail_test.go runs against a mock I wrote, which means it
 *  agrees with whatever I assumed. That is not a hypothetical weakness: the
 *  GitHub Action for this API passed 21 mocked tests and then failed on the
 *  first real email, and the Attachment fields in this very SDK were guessed
 *  wrong until a real message was inspected.
 *
 *  So this file talks to production. It is skipped unless BTM_API_KEY is set,
 *  so `go test ./...` still works offline with no key.
 *
 *  WHAT THIS CANNOT COVER, stated plainly rather than left to be discovered:
 *  nothing here receives an email. A GitHub runner cannot send SMTP to the
 *  inbox, so the OTP and link extraction paths, and the already-arrived branch
 *  of WaitForMessage, are not exercised against real mail here. Those response
 *  shapes were captured from the live API by hand on 18 November 2026 and are
 *  asserted as verbatim fixtures in tempmail_test.go. Real end-to-end mail
 *  delivery is tested from the server itself, where sendmail is available.
 *
 *  Cost per run: about a dozen requests and four inboxes of quota.
 * ========================================================================= */

func liveClient(t *testing.T) (*tempmail.Client, context.Context) {
	t.Helper()
	key := os.Getenv("BTM_API_KEY")
	if key == "" {
		t.Skip("BTM_API_KEY is not set, so the live API test is skipped")
	}
	client := tempmail.New(tempmail.WithAPIKey(key))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	return client, ctx
}

func TestLiveAPI(t *testing.T) {
	client, ctx := liveClient(t)

	var domain string

	t.Run("health", func(t *testing.T) {
		health, err := client.Health(ctx)
		if err != nil {
			t.Fatalf("health: %v", err)
		}
		if health.Status != "ok" {
			t.Errorf("status = %q, want ok", health.Status)
		}
		t.Logf("api version %s", health.Version)
	})

	t.Run("usage", func(t *testing.T) {
		usage, err := client.Usage(ctx)
		if err != nil {
			t.Fatalf("usage: %v", err)
		}
		// The key being accepted is the point: a wrong header name or a
		// rejected key shows up here rather than three tests later.
		if !usage.Paid {
			t.Errorf("expected a paid plan, got %q", usage.Plan)
		}
		if usage.Hourly.Limit == 0 {
			t.Error("hourly limit came back as zero, so the quota block did not parse")
		}
		if usage.Key == nil {
			t.Fatal("a keyed call should carry a key block")
		}
		if usage.Key.LastFour == "" {
			t.Error("key.last_four was empty")
		}
		// Never log the key itself. Four characters is enough to tell keys
		// apart, which is exactly why the API returns only that.
		t.Logf("plan %s, key ...%s, %d of %d requests left this hour",
			usage.Plan, usage.Key.LastFour, usage.Hourly.Remaining, usage.Hourly.Limit)

		if usage.Hourly.Remaining < 100 {
			t.Skipf("only %d requests left this hour, stopping rather than eating the quota", usage.Hourly.Remaining)
		}
	})

	t.Run("domains", func(t *testing.T) {
		domains, err := client.Domains(ctx)
		if err != nil {
			t.Fatalf("domains: %v", err)
		}
		if len(domains) == 0 {
			t.Fatal("no domains came back, so no inbox could be created")
		}
		domain = domains[0]
		t.Logf("%d domains, first is %s", len(domains), domain)
	})

	t.Run("inbox lifecycle", func(t *testing.T) {
		inbox, cleanup, err := client.NewTestInbox(ctx)
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		defer cleanup()

		if inbox.Address == "" {
			t.Fatal("no address")
		}
		// The space-separated timestamp format with no timezone is the one
		// worth checking against production, since it is the one a naive
		// time.Parse would reject.
		if inbox.ExpiresAt.IsZero() {
			t.Error("expires_at did not parse")
		}
		if !inbox.ExpiresAt.After(time.Now()) {
			t.Errorf("expires_at %v is not in the future, so it was probably parsed in the wrong zone", inbox.ExpiresAt)
		}
		t.Logf("created %s, expires %s", inbox.Address, inbox.ExpiresAt.UTC().Format(time.RFC3339))

		info, err := client.Inbox(ctx, inbox.Address)
		if err != nil {
			t.Fatalf("metadata: %v", err)
		}
		if info.Address != inbox.Address {
			t.Errorf("metadata address = %q, want %q", info.Address, inbox.Address)
		}

		list, err := client.Messages(ctx, inbox.Address, nil)
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		if len(list.Messages) != 0 {
			t.Errorf("a brand new inbox held %d messages", len(list.Messages))
		}
		// These six fields were missing from the published docs entirely, so
		// confirm production really sends them.
		if list.Limit == 0 {
			t.Error("limit was absent from the listing response")
		}
		if list.ScanLimitReached {
			t.Error("scan_limit_reached true on an empty inbox")
		}
		t.Logf("empty listing: limit %d offset %d returned %d has_more %v scanned %d",
			list.Limit, list.Offset, list.Returned, list.HasMore, list.Scanned)

		filtered, err := client.Messages(ctx, inbox.Address, &tempmail.ListOptions{
			Subject: "verify",
			Limit:   5,
		})
		if err != nil {
			t.Fatalf("filtered list: %v", err)
		}
		if filtered.Limit != 5 {
			t.Errorf("limit=5 was not honoured, got %d", filtered.Limit)
		}

		start := time.Now()
		_, err = client.WaitForMessage(ctx, inbox.Address, &tempmail.WaitOptions{Timeout: 8 * time.Second})
		if !errors.Is(err, tempmail.ErrNoMessage) {
			t.Fatalf("waiting on an inbox nobody emailed should give ErrNoMessage, got %v", err)
		}
		elapsed := time.Since(start)
		if elapsed < 5*time.Second {
			t.Errorf("gave up after %s, so the long poll is not actually holding the connection", elapsed)
		}
		t.Logf("waited %s then reported no message, as expected", elapsed.Round(time.Millisecond))
	})

	t.Run("delete is safe to repeat", func(t *testing.T) {
		inbox, err := client.CreateInbox(ctx, nil)
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		if err := client.DeleteInbox(ctx, inbox.Address); err != nil {
			t.Fatalf("first delete: %v", err)
		}
		// This is what makes a deferred cleanup safe, so it has to hold
		// against production and not just against the mock.
		if err := client.DeleteInbox(ctx, inbox.Address); err != nil {
			t.Fatalf("second delete should be a no-op, got %v", err)
		}
	})

	t.Run("bulk charges one request per inbox", func(t *testing.T) {
		batch, err := client.BulkCreateInboxes(ctx, &tempmail.BulkCreateRequest{Count: 2})
		if err != nil {
			t.Fatalf("bulk: %v", err)
		}
		defer func() {
			for _, address := range batch.Addresses() {
				_ = client.DeleteInbox(context.Background(), address)
			}
		}()

		if batch.Count != 2 || len(batch.Inboxes) != 2 {
			t.Fatalf("asked for 2, got count=%d inboxes=%d", batch.Count, len(batch.Inboxes))
		}
		if batch.QuotaCharged != 2 {
			t.Errorf("quota_charged = %d, want 2", batch.QuotaCharged)
		}
		for i, inbox := range batch.Inboxes {
			if inbox.Address == "" {
				t.Errorf("inbox %d has no address", i)
			}
		}
		t.Logf("bulk created %v", batch.Addresses())
	})

	t.Run("a missing inbox is a not-found", func(t *testing.T) {
		_, err := client.Inbox(ctx, "definitely-not-a-real-inbox-99999@alagen.site")
		if err == nil {
			t.Fatal("expected an error for an inbox that does not exist")
		}
		if !tempmail.IsNotFound(err) {
			t.Errorf("should classify as not found, got %v", err)
		}
	})

	t.Run("a bad key is unauthorized", func(t *testing.T) {
		// Proves the error mapping against production rather than against a
		// mock that returns whatever status I told it to.
		bad := tempmail.New(tempmail.WithAPIKey("btm_sk_live_0000000000000000000000000000000"))
		_, err := bad.BulkCreateInboxes(ctx, &tempmail.BulkCreateRequest{Count: 1})
		if err == nil {
			t.Fatal("a nonsense key should not be accepted")
		}

		// Separate "the API refused us" from "we never reached the API".
		// Without this, an outage or a blocked egress route reports as a
		// broken error mapping and sends the reader to the wrong file.
		var apiErr *tempmail.APIError
		if !errors.As(err, &apiErr) {
			t.Fatalf("never reached the API, so this proves nothing about error handling: %v", err)
		}
		if !tempmail.IsUnauthorized(err) && !tempmail.IsPaymentRequired(err) && !tempmail.IsRateLimited(err) {
			t.Errorf("a bad key gave HTTP %d, which none of the helpers classify: %v", apiErr.StatusCode, err)
		}
		t.Logf("rejected as expected: %v", err)
	})
}

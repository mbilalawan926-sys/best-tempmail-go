package tempmail

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

/* ===========================================================================
 *  Harness
 *
 *  Every test runs the real client against an httptest server and inspects
 *  both the response handling and the requests that were actually made. A mock
 *  that answers everything proves very little, so several of these mocks
 *  deliberately REFUSE to answer endpoints the client must not call.
 * ========================================================================= */

type recorder struct {
	mu   sync.Mutex
	seen []string
	body map[string]string
}

func (r *recorder) record(req *http.Request) {
	var body string
	if req.Body != nil {
		raw, _ := io.ReadAll(req.Body)
		body = string(raw)
	}
	key := req.Method + " " + req.URL.RequestURI()

	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, key)
	if r.body == nil {
		r.body = map[string]string{}
	}
	if body != "" {
		r.body[key] = body
	}
}

func (r *recorder) paths() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.seen))
	copy(out, r.seen)
	return out
}

func (r *recorder) called(substr string) bool {
	for _, p := range r.paths() {
		if strings.Contains(p, substr) {
			return true
		}
	}
	return false
}

func (r *recorder) count(substr string) int {
	n := 0
	for _, p := range r.paths() {
		if strings.Contains(p, substr) {
			n++
		}
	}
	return n
}

func (r *recorder) bodyFor(key string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.body[key]
}

func newTestClient(t *testing.T, handler http.HandlerFunc) (*Client, *recorder) {
	t.Helper()
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	return New(WithBaseURL(srv.URL), WithAPIKey("btm_sk_test_abcd")), rec
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func ctxt(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

/* ===========================================================================
 *  Timestamps: the API uses two formats and one of them has no timezone
 * ========================================================================= */

func TestTimestampParsesBothFormats(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"rfc3339 with millis", `"2026-07-04T20:01:00.000Z"`, "2026-07-04T20:01:00Z"},
		{"rfc3339 with offset", `"2026-07-04T20:01:00+05:00"`, "2026-07-04T15:01:00Z"},
		{"space separated, treated as UTC", `"2026-11-17 14:03:38"`, "2026-11-17T14:03:38Z"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var ts Timestamp
			if err := ts.UnmarshalJSON([]byte(c.in)); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := ts.UTC().Format(time.RFC3339); got != c.want {
				t.Fatalf("got %s, want %s", got, c.want)
			}
		})
	}
}

func TestTimestampEmptyAndNullAreZeroNotErrors(t *testing.T) {
	for _, in := range []string{`""`, `null`} {
		var ts Timestamp
		if err := ts.UnmarshalJSON([]byte(in)); err != nil {
			t.Fatalf("%s: unexpected error: %v", in, err)
		}
		if !ts.IsZero() {
			t.Fatalf("%s: expected the zero time, got %v", in, ts)
		}
	}
}

func TestTimestampRejectsGarbage(t *testing.T) {
	var ts Timestamp
	if err := ts.UnmarshalJSON([]byte(`"not a date"`)); err == nil {
		t.Fatal("expected an error for an unparseable time")
	}
}

/* ===========================================================================
 *  Inboxes
 * ========================================================================= */

func TestCreateInboxSendsNoBodyWhenNothingIsRequested(t *testing.T) {
	client, rec := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "btm_sk_test_abcd" {
			t.Errorf("api key not sent, got headers %v", r.Header)
		}
		writeJSON(w, 200, `{
			"success": true,
			"address": "myprefix@alagen.site",
			"created_at": "2026-11-17 14:03:38",
			"expires_at": "2026-11-17 16:03:38",
			"lifetime_minutes": 120
		}`)
	})

	inbox, err := client.CreateInbox(ctxt(t), nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if inbox.Address != "myprefix@alagen.site" {
		t.Errorf("address = %q", inbox.Address)
	}
	if inbox.LifetimeMinutes != 120 {
		t.Errorf("lifetime = %d", inbox.LifetimeMinutes)
	}
	if got := inbox.ExpiresAt.UTC().Format(time.RFC3339); got != "2026-11-17T16:03:38Z" {
		t.Errorf("expires_at = %s", got)
	}
	if body := rec.bodyFor("POST /inboxes"); body != "" {
		t.Errorf("expected no request body, sent %q", body)
	}
}

func TestCreateInboxSendsOnlyTheFieldsThatWereSet(t *testing.T) {
	client, rec := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"address":"chosen@alagen.site"}`)
	})

	_, err := client.CreateInbox(ctxt(t), &CreateInboxRequest{Username: "chosen"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	body := rec.bodyFor("POST /inboxes")
	if !strings.Contains(body, `"username":"chosen"`) {
		t.Errorf("username missing from body %q", body)
	}
	if strings.Contains(body, "domain") || strings.Contains(body, "lifetime_minutes") {
		t.Errorf("unset fields were sent: %q", body)
	}
}

func TestCreateInboxErrorsWhenNoAddressComesBack(t *testing.T) {
	client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"success":true}`)
	})
	if _, err := client.CreateInbox(ctxt(t), nil); err == nil {
		t.Fatal("expected an error when the response carries no address")
	}
}

func TestBulkCreateInboxes(t *testing.T) {
	client, rec := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{
			"success": true,
			"count": 2,
			"quota_charged": 2,
			"lifetime_minutes": 120,
			"inboxes": [
				{"address":"fosilu8914@simtim.site","created_at":"2026-11-17 14:03:38","expires_at":"2026-11-17 16:03:38"},
				{"address":"dexihi2407@linsal.site","created_at":"2026-11-17 14:03:38","expires_at":"2026-11-17 16:03:38"}
			]
		}`)
	})

	res, err := client.BulkCreateInboxes(ctxt(t), &BulkCreateRequest{Count: 2})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.QuotaCharged != 2 {
		t.Errorf("quota_charged = %d, want 2", res.QuotaCharged)
	}
	addrs := res.Addresses()
	if len(addrs) != 2 || addrs[0] != "fosilu8914@simtim.site" {
		t.Errorf("Addresses() = %v", addrs)
	}
	if body := rec.bodyFor("POST /inboxes/bulk"); !strings.Contains(body, `"count":2`) {
		t.Errorf("count missing from body %q", body)
	}
}

func TestBulkCreateInboxesRejectsBadCountWithoutCallingTheAPI(t *testing.T) {
	client, rec := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("the API must not be called for a count that cannot be valid")
	})

	for _, count := range []int{0, -1, MaxBulkInboxes + 1} {
		if _, err := client.BulkCreateInboxes(ctxt(t), &BulkCreateRequest{Count: count}); err == nil {
			t.Errorf("count %d: expected an error", count)
		}
	}
	if _, err := client.BulkCreateInboxes(ctxt(t), nil); err == nil {
		t.Error("nil request: expected an error")
	}
	if len(rec.paths()) != 0 {
		t.Errorf("expected no requests, made %v", rec.paths())
	}
}

func TestDeleteInboxTreatsAMissingInboxAsSuccess(t *testing.T) {
	// Cleanup runs in a deferred call, often after the thing it is cleaning up
	// has already expired. Turning a passing test red for tidying up after
	// itself would be a bad trade.
	client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 404, `{"error":"Inbox not found"}`)
	})
	if err := client.DeleteInbox(ctxt(t), "gone@alagen.site"); err != nil {
		t.Fatalf("expected nil error for an already-absent inbox, got %v", err)
	}
}

func TestNewTestInboxCleanupDeletesAndSurvivesACancelledContext(t *testing.T) {
	client, rec := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			writeJSON(w, 200, `{"success":true,"deleted":true}`)
			return
		}
		writeJSON(w, 200, `{"address":"temp@alagen.site"}`)
	})

	ctx, cancel := context.WithCancel(context.Background())
	inbox, cleanup, err := client.NewTestInbox(ctx)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Cancelling the test's context is exactly when cleanup matters most, so
	// cleanup must not inherit it.
	cancel()
	cleanup()

	if !rec.called("DELETE /inboxes/temp@alagen.site") {
		t.Errorf("cleanup did not delete the inbox; calls were %v", rec.paths())
	}
	_ = inbox
}

func TestPlusAddressedAddressSurvivesThePath(t *testing.T) {
	// Mail to user+tag@domain arrives at user@domain. In a URL path segment a
	// plus is a literal plus, not an encoded space, so it must reach the
	// server unchanged.
	client, rec := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"success":true,"messages":[]}`)
	})
	if _, err := client.Messages(ctxt(t), "user+netflix@alagen.site", nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !rec.called("/inboxes/user+netflix@alagen.site/messages") {
		t.Errorf("address was mangled in the path: %v", rec.paths())
	}
}

/* ===========================================================================
 *  Message listing: filters, paging, and the fields that make an empty
 *  result interpretable
 * ========================================================================= */

func TestMessagesBuildsEveryQueryParameter(t *testing.T) {
	client, rec := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"success":true,"messages":[]}`)
	})

	yes := true
	_, err := client.Messages(ctxt(t), "a@b.site", &ListOptions{
		Limit:          20,
		Offset:         40,
		From:           "service.com",
		Subject:        "verify",
		Query:          "ORD-48812",
		Since:          time.Date(2026, 7, 4, 0, 0, 0, 0, time.UTC),
		Until:          time.Date(2026, 7, 5, 0, 0, 0, 0, time.UTC),
		HasAttachments: &yes,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	got := rec.paths()[0]
	for _, want := range []string{
		"limit=20", "offset=40", "from=service.com", "subject=verify",
		"q=ORD-48812", "since=2026-07-04T00%3A00%3A00Z",
		"until=2026-07-05T00%3A00%3A00Z", "has_attachments=true",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("query missing %s\n  got: %s", want, got)
		}
	}
}

func TestMessagesOmitsUnsetFilters(t *testing.T) {
	client, rec := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"success":true,"messages":[]}`)
	})
	if _, err := client.Messages(ctxt(t), "a@b.site", nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := rec.paths()[0]; strings.Contains(got, "?") {
		t.Errorf("nil options should send no query string, got %s", got)
	}
}

func TestHasAttachmentsFalseIsSentAndIsNotTheSameAsUnset(t *testing.T) {
	client, rec := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"success":true,"messages":[]}`)
	})
	no := false
	if _, err := client.Messages(ctxt(t), "a@b.site", &ListOptions{HasAttachments: &no}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(rec.paths()[0], "has_attachments=false") {
		t.Errorf("explicit false was dropped: %s", rec.paths()[0])
	}
}

func TestListOptionsValidationHappensBeforeAnyRequest(t *testing.T) {
	client, rec := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("the API must not be called with out-of-range paging")
	})

	for _, opts := range []*ListOptions{
		{Limit: MaxListLimit + 1},
		{Limit: -1},
		{Offset: MaxListOffset + 1},
		{Offset: -1},
	} {
		if _, err := client.Messages(ctxt(t), "a@b.site", opts); err == nil {
			t.Errorf("%+v: expected a validation error", opts)
		}
	}
	if len(rec.paths()) != 0 {
		t.Errorf("expected no requests, made %v", rec.paths())
	}
}

func TestMessagesParsesPagingAndScanFields(t *testing.T) {
	client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{
			"success": true,
			"address": "a@b.site",
			"messages": [{"id":"m1","from":"x@y.com","subject":"hi","date":"2026-07-04T20:01:00.000Z","has_attachments":false}],
			"limit": 100, "offset": 0, "returned": 1,
			"has_more": true, "scanned": 250, "scan_limit_reached": true
		}`)
	})

	list, err := client.Messages(ctxt(t), "a@b.site", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !list.HasMore || list.Scanned != 250 || !list.ScanLimitReached || list.Returned != 1 {
		t.Fatalf("paging fields wrong: %+v", list)
	}
	if list.Messages[0].Date.UTC().Format(time.RFC3339) != "2026-07-04T20:01:00Z" {
		t.Errorf("date = %v", list.Messages[0].Date)
	}
}

func TestMessageReadsTheNestedObject(t *testing.T) {
	client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{
			"success": true,
			"message": {
				"id": "m1", "from": "x@y.com", "to": "a@b.site",
				"subject": "Your code", "date": "2026-07-04T20:01:00.000Z",
				"text": "Your code is 123456", "html": "<p>Your code is 123456</p>",
				"attachments": []
			}
		}`)
	})

	msg, err := client.Message(ctxt(t), "a@b.site", "m1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// ID and Subject are promoted from the embedded summary.
	if msg.ID != "m1" || msg.Subject != "Your code" {
		t.Errorf("embedded summary did not unmarshal: %+v", msg)
	}
	if msg.Text != "Your code is 123456" || msg.To != "a@b.site" {
		t.Errorf("body fields wrong: %+v", msg)
	}
}

/* ===========================================================================
 *  Extraction
 * ========================================================================= */

func TestOTPParsesCandidates(t *testing.T) {
	client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{
			"success": true, "message_id": "m1",
			"code": "004007", "confidence": "high",
			"candidates": [{"code":"004007","score":6},{"code":"293679","score":2}]
		}`)
	})

	otp, err := client.OTP(ctxt(t), "a@b.site", "m1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// A leading zero is the whole reason this is a string and not an int.
	if otp.Code != "004007" {
		t.Errorf("code = %q, want 004007 with its leading zero intact", otp.Code)
	}
	if otp.Confidence != ConfidenceHigh || len(otp.Candidates) != 2 {
		t.Errorf("otp = %+v", otp)
	}
}

func TestLinksTypesAndDestination(t *testing.T) {
	client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{
			"success": true, "message_id": "m1",
			"action_url": "https://example.com/verify?token=abc",
			"confidence": "high",
			"links": [
				{"url":"https://click.tracker/xyz","unwrapped_url":"https://example.com/verify?token=abc","text":"Confirm","type":"action","score":9},
				{"url":"https://example.com/unsubscribe","unwrapped_url":null,"text":"Unsubscribe","type":"unsubscribe","score":0}
			]
		}`)
	})

	links, err := client.Links(ctxt(t), "a@b.site", "m1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if links.ActionURL != "https://example.com/verify?token=abc" {
		t.Errorf("action_url = %q", links.ActionURL)
	}
	if got := links.Links[0].Destination(); got != "https://example.com/verify?token=abc" {
		t.Errorf("Destination should prefer the unwrapped URL, got %q", got)
	}
	if got := links.Links[1].Destination(); got != "https://example.com/unsubscribe" {
		t.Errorf("Destination should fall back to the URL, got %q", got)
	}
	action := links.ActionLinks()
	if len(action) != 1 || action[0].Type != LinkAction {
		t.Errorf("ActionLinks() = %+v", action)
	}
}

func TestAttachmentReadsFilenameFromTheHeader(t *testing.T) {
	client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("Content-Disposition", `attachment; filename="invoice.pdf"`)
		w.WriteHeader(200)
		_, _ = io.WriteString(w, "%PDF-1.4 fake")
	})

	file, err := client.Attachment(ctxt(t), "a@b.site", "m1", 0)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer file.Close()

	if file.Filename != "invoice.pdf" {
		t.Errorf("filename = %q", file.Filename)
	}
	if file.ContentType != "application/pdf" {
		t.Errorf("content type = %q", file.ContentType)
	}
	data, _ := io.ReadAll(file)
	if !strings.HasPrefix(string(data), "%PDF") {
		t.Errorf("body = %q", data)
	}
}

func TestAttachmentMetadataMatchesTheLiveAPI(t *testing.T) {
	// This fixture is copied verbatim from a real message delivered to a real
	// inbox on 18 November 2026, because the field names were guessed wrong
	// the first time: content_type instead of mime, with index, downloadable
	// and requires_plan missed altogether. Guessing a response shape is how
	// an SDK ends up handing people blank fields.
	client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{
			"success": true,
			"message": {
				"id": "fdf1ed83d063fb5e",
				"from": "\"Billing\" <billing@example.com>",
				"to": "wexugo9519@alagen.site",
				"subject": "Your invoice is attached",
				"date": "2026-11-18T12:27:32.000Z",
				"text": "Your invoice is attached.\n\nVerification code: 558219\n",
				"attachments": [
					{"index":0,"filename":"invoice.pdf","mime":"application/pdf","size":69,"downloadable":false,"requires_plan":"pro"},
					{"index":1,"filename":"items.csv","mime":"text/csv","size":22,"downloadable":false,"requires_plan":"pro"}
				]
			}
		}`)
	})

	msg, err := client.Message(ctxt(t), "wexugo9519@alagen.site", "fdf1ed83d063fb5e")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(msg.Attachments) != 2 {
		t.Fatalf("got %d attachments", len(msg.Attachments))
	}

	pdf := msg.Attachments[0]
	if pdf.Index != 0 || pdf.Filename != "invoice.pdf" || pdf.MIME != "application/pdf" || pdf.Size != 69 {
		t.Errorf("pdf = %+v", pdf)
	}
	if pdf.Downloadable {
		t.Error("downloadable should be false on a non-Pro plan")
	}
	if pdf.RequiresPlan != "pro" {
		t.Errorf("requires_plan = %q", pdf.RequiresPlan)
	}
	if csv := msg.Attachments[1]; csv.Index != 1 || csv.MIME != "text/csv" {
		t.Errorf("csv = %+v", csv)
	}
}

func TestDownloadAttachmentRefusesWithoutARequestWhenThePlanForbidsIt(t *testing.T) {
	client, rec := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("should not have made a request for an attachment the plan cannot fetch")
	})

	att := Attachment{Index: 0, Filename: "invoice.pdf", Downloadable: false, RequiresPlan: "pro"}
	_, err := client.DownloadAttachment(ctxt(t), "a@b.site", "m1", att)
	if err == nil {
		t.Fatal("expected an error")
	}
	// The error has to name both the file and the plan, or it tells the reader
	// less than the bare 402 it was meant to improve on.
	if !strings.Contains(err.Error(), "invoice.pdf") || !strings.Contains(err.Error(), "pro") {
		t.Errorf("unhelpful error: %v", err)
	}
	if len(rec.paths()) != 0 {
		t.Errorf("made requests: %v", rec.paths())
	}
}

func TestDownloadAttachmentUsesTheServersIndexNotTheSlicePosition(t *testing.T) {
	client, rec := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/csv")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, "name,amount\n")
	})

	// Index 3 while sitting first in the slice. They agree in practice, but
	// the server owns this number.
	att := Attachment{Index: 3, Filename: "items.csv", MIME: "text/csv", Downloadable: true}
	file, err := client.DownloadAttachment(ctxt(t), "a@b.site", "m1", att)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer file.Close()

	if !rec.called("/attachments/3") {
		t.Errorf("wrong index used: %v", rec.paths())
	}
}

func TestAttachmentRejectsNegativeIndexWithoutCallingTheAPI(t *testing.T) {
	client, rec := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("must not call the API for a negative index")
	})
	if _, err := client.Attachment(ctxt(t), "a@b.site", "m1", -1); err == nil {
		t.Fatal("expected an error")
	}
	if len(rec.paths()) != 0 {
		t.Errorf("made requests: %v", rec.paths())
	}
}

/* ===========================================================================
 *  THE REGRESSION TEST
 *
 *  The GitHub Action for this API passed 21 mocked tests and then failed on
 *  the first real email, because /wait signals mail ARRIVING and cannot see a
 *  message that landed before the call started. Its mock returned a message
 *  from /wait whenever asked, so it could not express the difference.
 *
 *  These mocks REFUSE to answer /wait at all. If the client ever stops
 *  checking the inbox first, these fail.
 * ========================================================================= */

func TestWaitForMessageFindsMailThatHadAlreadyArrived(t *testing.T) {
	client, rec := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/wait") {
			t.Error("the client long-polled instead of looking at what was already in the inbox")
			writeJSON(w, 500, `{"error":"/wait must not be called here"}`)
			return
		}
		writeJSON(w, 200, `{
			"success": true, "address": "a@b.site",
			"messages": [{"id":"already-here","from":"x@y.com","subject":"Please confirm","date":"2026-11-17T14:03:38.000Z"}],
			"limit": 1, "offset": 0, "returned": 1, "has_more": false
		}`)
	})

	msg, err := client.WaitForMessage(ctxt(t), "a@b.site", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if msg.ID != "already-here" {
		t.Errorf("id = %q", msg.ID)
	}
	if rec.called("/wait") {
		t.Errorf("/wait was called: %v", rec.paths())
	}
}

func TestWaitForCodeFindsMailThatHadAlreadyArrived(t *testing.T) {
	client, rec := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/wait"):
			t.Error("the client long-polled instead of looking at what was already in the inbox")
			writeJSON(w, 500, `{"error":"/wait must not be called here"}`)
		case strings.HasSuffix(r.URL.Path, "/otp"):
			writeJSON(w, 200, `{"success":true,"message_id":"already-here","code":"004007","confidence":"high"}`)
		default:
			writeJSON(w, 200, `{"success":true,"messages":[{"id":"already-here","subject":"Please confirm"}]}`)
		}
	})

	code, err := client.WaitForCode(ctxt(t), "a@b.site", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if code != "004007" {
		t.Errorf("code = %q", code)
	}
	if rec.called("/wait") {
		t.Errorf("/wait was called: %v", rec.paths())
	}
}

/* ===========================================================================
 *  Waiting: the rest of the behaviour
 * ========================================================================= */

func TestWaitForMessageLongPollsWhenTheInboxIsEmpty(t *testing.T) {
	var waits int
	var mu sync.Mutex

	client, rec := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/wait") {
			writeJSON(w, 200, `{"success":true,"messages":[]}`)
			return
		}
		mu.Lock()
		waits++
		n := waits
		mu.Unlock()

		// First poll times out, which is a 200 and not a failure. Second
		// delivers. The client must go round rather than giving up.
		if n == 1 {
			writeJSON(w, 200, `{"success":true,"message":null,"timed_out":true}`)
			return
		}
		writeJSON(w, 200, `{"success":true,"message":{"id":"arrived","subject":"Verify"}}`)
	})

	msg, err := client.WaitForMessage(ctxt(t), "a@b.site", &WaitOptions{Timeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if msg.ID != "arrived" {
		t.Errorf("id = %q", msg.ID)
	}
	if rec.count("/wait") != 2 {
		t.Errorf("expected 2 long polls, got %d: %v", rec.count("/wait"), rec.paths())
	}
}

func TestWaitForMessageNeverLongPollsWhenAFilterIsSet(t *testing.T) {
	// /wait cannot filter. It would return the first message to arrive,
	// which in a real signup is often the welcome email rather than the
	// verification email.
	var polls int
	var mu sync.Mutex

	client, rec := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/wait") {
			t.Error("/wait cannot filter and must not be used when a filter is set")
			writeJSON(w, 500, `{"error":"no"}`)
			return
		}
		if !strings.Contains(r.URL.RawQuery, "subject=verify") {
			t.Errorf("filter was not passed through: %s", r.URL.RawQuery)
		}
		mu.Lock()
		polls++
		n := polls
		mu.Unlock()

		if n < 3 {
			writeJSON(w, 200, `{"success":true,"messages":[]}`)
			return
		}
		writeJSON(w, 200, `{"success":true,"messages":[{"id":"filtered","subject":"verify your email"}]}`)
	})

	msg, err := client.WaitForMessage(ctxt(t), "a@b.site", &WaitOptions{
		Timeout: 15 * time.Second,
		Subject: "verify",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if msg.ID != "filtered" {
		t.Errorf("id = %q", msg.ID)
	}
	if rec.called("/wait") {
		t.Errorf("/wait was called: %v", rec.paths())
	}
}

func TestWaitForMessageReturnsErrNoMessageOnTimeout(t *testing.T) {
	client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/wait") {
			writeJSON(w, 200, `{"success":true,"message":null,"timed_out":true}`)
			return
		}
		writeJSON(w, 200, `{"success":true,"messages":[]}`)
	})

	_, err := client.WaitForMessage(ctxt(t), "a@b.site", &WaitOptions{Timeout: 80 * time.Millisecond})
	if !errors.Is(err, ErrNoMessage) {
		t.Fatalf("expected ErrNoMessage, got %v", err)
	}
	// The address belongs in the message: a test failing on a timeout should
	// say which inbox it was watching.
	if !strings.Contains(err.Error(), "a@b.site") {
		t.Errorf("error should name the inbox: %v", err)
	}
}

func TestWaitStopsWhenTheContextIsCancelled(t *testing.T) {
	client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"success":true,"messages":[]}`)
	})

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := client.WaitForMessage(ctx, "a@b.site", &WaitOptions{
		Timeout: 30 * time.Second,
		Subject: "verify",
	})
	if err == nil {
		t.Fatal("expected an error")
	}
	if errors.Is(err, ErrNoMessage) {
		t.Errorf("cancellation should not look like a timeout: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("took %s, so cancellation was not noticed promptly", elapsed)
	}
}

func TestWaitForCodeErrorsWhenNoCodeCouldBeExtracted(t *testing.T) {
	// A caller asking for a bare string has nowhere to put "the mail arrived
	// but held no code", and would otherwise type an empty string into the
	// form under test.
	client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/otp") {
			writeJSON(w, 200, `{"success":true,"message_id":"m1","code":null,"confidence":"none"}`)
			return
		}
		writeJSON(w, 200, `{"success":true,"messages":[{"id":"m1","subject":"Newsletter"}]}`)
	})

	if _, err := client.WaitForCode(ctxt(t), "a@b.site", nil); err == nil {
		t.Fatal("expected an error when no code was found")
	}
}

func TestWaitForOTPDoesNotErrorWhenNoCodeWasFound(t *testing.T) {
	// The structured call is different: the message did arrive, and the caller
	// may want to inspect Candidates.
	client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/otp") {
			writeJSON(w, 200, `{"success":true,"message_id":"m1","code":"","confidence":"none","candidates":[]}`)
			return
		}
		writeJSON(w, 200, `{"success":true,"messages":[{"id":"m1"}]}`)
	})

	otp, err := client.WaitForOTP(ctxt(t), "a@b.site", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if otp.Code != "" || otp.Confidence != ConfidenceNone {
		t.Errorf("otp = %+v", otp)
	}
}

func TestWaitClampsToTheServerMaximum(t *testing.T) {
	client, rec := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"success":true,"message":{"id":"m1"}}`)
	})
	if _, err := client.Wait(ctxt(t), "a@b.site", 10*time.Minute); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !rec.called("timeout=55") {
		t.Errorf("expected the request to be clamped to 55s, got %v", rec.paths())
	}
}

func TestWaitReturnsErrNoMessageWhenTheServerTimesOut(t *testing.T) {
	client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"success":true,"message":null,"timed_out":true}`)
	})
	_, err := client.Wait(ctxt(t), "a@b.site", time.Second)
	if !errors.Is(err, ErrNoMessage) {
		t.Fatalf("expected ErrNoMessage, got %v", err)
	}
}

/* ===========================================================================
 *  Errors
 * ========================================================================= */

func TestErrorClassification(t *testing.T) {
	cases := []struct {
		status int
		check  func(error) bool
		name   string
	}{
		{401, IsUnauthorized, "unauthorized"},
		{402, IsPaymentRequired, "payment required"},
		{404, IsNotFound, "not found"},
		{429, IsRateLimited, "rate limited"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, c.status, `{"error":"nope","request_id":"req-123"}`)
			})
			_, err := client.Inbox(ctxt(t), "a@b.site")
			if err == nil {
				t.Fatal("expected an error")
			}
			if !c.check(err) {
				t.Errorf("%d was not classified by its helper: %v", c.status, err)
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("not an *APIError: %v", err)
			}
			if apiErr.StatusCode != c.status || apiErr.RequestID != "req-123" {
				t.Errorf("apiErr = %+v", apiErr)
			}
			// The request id has to be in the message, because that is the
			// only thing a support email can quote.
			if !strings.Contains(err.Error(), "req-123") {
				t.Errorf("message omits the request id: %v", err)
			}
		})
	}
}

func TestErrorCarriesRetryAfterAndUpgradeLink(t *testing.T) {
	client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "42")
		writeJSON(w, 429, `{"error":"rate limited","upgrade":"https://best-tempmail.com/api/pricing"}`)
	})

	_, err := client.Inbox(ctxt(t), "a@b.site")
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("not an *APIError: %v", err)
	}
	if apiErr.RetryAfter != 42*time.Second {
		t.Errorf("RetryAfter = %v, want 42s", apiErr.RetryAfter)
	}
	if apiErr.Upgrade == "" {
		t.Error("upgrade link was dropped")
	}
}

func TestNonJSONErrorBodyStillProducesAUsefulMessage(t *testing.T) {
	// A misbehaving proxy returns HTML, and "502" on its own tells the reader
	// nothing about where it came from.
	client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(502)
		_, _ = io.WriteString(w, "<html><body>Bad Gateway</body></html>")
	})

	_, err := client.Inbox(ctxt(t), "a@b.site")
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "502") || !strings.Contains(err.Error(), "Bad Gateway") {
		t.Errorf("unhelpful message: %v", err)
	}
}

func TestKeylessClientSendsNoAPIKeyHeader(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		if _, ok := r.Header["X-Api-Key"]; ok {
			t.Error("a keyless client must not send an x-api-key header at all")
		}
		writeJSON(w, 200, `{"success":true,"plan":"free","paid":false}`)
	}))
	defer srv.Close()

	client := New(WithBaseURL(srv.URL))
	if _, err := client.Usage(ctxt(t)); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestWithBaseURLTrimsATrailingSlash(t *testing.T) {
	c := New(WithBaseURL("https://example.com/v1/"))
	if c.baseURL != "https://example.com/v1" {
		t.Errorf("baseURL = %q", c.baseURL)
	}
}

/* ===========================================================================
 *  Usage
 * ========================================================================= */

func TestUsageKeyedAndKeyless(t *testing.T) {
	t.Run("keyed", func(t *testing.T) {
		client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, `{
				"success": true, "plan": "founders", "paid": true,
				"hourly": {"limit":2000,"used":15,"remaining":1985,"resets_at":"2026-11-17T14:19:05.000Z","resets_in_seconds":927},
				"lifetime_requests": 9766,
				"key": {"id":3,"last_four":"4cf2","status":"active","created_at":"2026-08-17T07:35:58.000Z","last_used_at":"2026-11-17T14:03:38.000Z"},
				"subscription": {"status":"active","expires_at":"2027-08-17T07:25:26.000Z","days_remaining":273,"in_grace_period":false}
			}`)
		})
		usage, err := client.Usage(ctxt(t))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !usage.Paid || usage.Hourly.Remaining != 1985 {
			t.Errorf("usage = %+v", usage)
		}
		if usage.Key == nil || usage.Key.LastFour != "4cf2" {
			t.Errorf("key = %+v", usage.Key)
		}
		if usage.Subscription == nil || usage.Subscription.DaysRemaining != 273 {
			t.Errorf("subscription = %+v", usage.Subscription)
		}
		if usage.InboxesCreatedToday != nil {
			t.Error("a paid plan has no daily cap, so this should be nil")
		}
	})

	t.Run("keyless", func(t *testing.T) {
		client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, `{
				"success": true, "plan": "free", "paid": false,
				"hourly": {"limit":150,"used":1,"remaining":149,"resets_in_seconds":3600},
				"inboxes_created_today": 0,
				"upgrade": "https://best-tempmail.com/api/pricing"
			}`)
		})
		usage, err := client.Usage(ctxt(t))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if usage.Paid || usage.Plan != "free" {
			t.Errorf("usage = %+v", usage)
		}
		// Nil and zero mean different things here: nil is "no daily cap
		// applies", zero is "the cap applies and none have been used".
		if usage.InboxesCreatedToday == nil {
			t.Fatal("inboxes_created_today should be present for a free caller")
		}
		if *usage.InboxesCreatedToday != 0 {
			t.Errorf("inboxes_created_today = %d", *usage.InboxesCreatedToday)
		}
		if usage.Key != nil || usage.Subscription != nil {
			t.Error("a keyless caller has no key or subscription block")
		}
	})
}

/* ===========================================================================
 *  Webhooks
 * ========================================================================= */

func sign(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func webhookHeaders(secret, timestamp string, body []byte) http.Header {
	h := http.Header{}
	h.Set(TimestampHeader, timestamp)
	h.Set(SignatureHeader, sign(secret, timestamp, body))
	return h
}

func TestParseWebhookAcceptsAGenuineDelivery(t *testing.T) {
	const secret = "whsec_test"
	body := []byte(`{"event":"message.received","timestamp":1788770115,"address":"a@b.site","message":{"id":"m1","subject":"Your code"}}`)
	ts := strconv.FormatInt(time.Now().Unix(), 10)

	event, err := ParseWebhook(secret, webhookHeaders(secret, ts, body), body)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if event.Event != "message.received" || event.Message.ID != "m1" {
		t.Errorf("event = %+v", event)
	}
}

func TestParseWebhookRejectsATamperedBody(t *testing.T) {
	// This is the attack the signature exists to stop: without it, anyone who
	// learns the URL could post a verification code of their choosing.
	const secret = "whsec_test"
	original := []byte(`{"event":"message.received","address":"a@b.site","message":{"id":"m1"}}`)
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	headers := webhookHeaders(secret, ts, original)

	tampered := []byte(`{"event":"message.received","address":"attacker@evil.site","message":{"id":"m1"}}`)
	if _, err := ParseWebhook(secret, headers, tampered); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("expected ErrInvalidSignature, got %v", err)
	}
}

func TestParseWebhookRejectsTheWrongSecretAndMissingHeaders(t *testing.T) {
	body := []byte(`{"event":"message.received"}`)
	ts := strconv.FormatInt(time.Now().Unix(), 10)

	if _, err := ParseWebhook("whsec_other", webhookHeaders("whsec_test", ts, body), body); !errors.Is(err, ErrInvalidSignature) {
		t.Errorf("wrong secret accepted: %v", err)
	}
	if _, err := ParseWebhook("whsec_test", http.Header{}, body); !errors.Is(err, ErrInvalidSignature) {
		t.Errorf("missing headers accepted: %v", err)
	}
	if _, err := ParseWebhook("", webhookHeaders("whsec_test", ts, body), body); err == nil {
		t.Error("an empty secret should be an error, not a pass")
	}
}

func TestParseWebhookRejectsAReplay(t *testing.T) {
	const secret = "whsec_test"
	body := []byte(`{"event":"message.received"}`)
	old := strconv.FormatInt(time.Now().Add(-2*time.Hour).Unix(), 10)

	if _, err := ParseWebhook(secret, webhookHeaders(secret, old, body), body); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("a two-hour-old delivery should be rejected, got %v", err)
	}
	// With the window switched off the same delivery verifies, which proves
	// the rejection was the timestamp and not the signature.
	if _, err := ParseWebhookWithTolerance(secret, webhookHeaders(secret, old, body), body, 0); err != nil {
		t.Fatalf("with tolerance disabled it should verify: %v", err)
	}
}

func TestParseWebhookAcceptsABareSignatureWithoutTheVersionPrefix(t *testing.T) {
	const secret = "whsec_test"
	body := []byte(`{"event":"message.received"}`)
	ts := strconv.FormatInt(time.Now().Unix(), 10)

	full := sign(secret, ts, body)
	bare := strings.TrimPrefix(full, "v1,")

	h := http.Header{}
	h.Set(TimestampHeader, ts)
	h.Set(SignatureHeader, bare)

	if _, err := ParseWebhook(secret, h, body); err != nil {
		t.Fatalf("a bare base64 signature should still verify: %v", err)
	}
}

func TestRegisterWebhookSendsTheURL(t *testing.T) {
	client, rec := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"success":true,"url":"https://x.test/hook","secret":"whsec_abc","note":"It is shown once."}`)
	})
	reg, err := client.RegisterWebhook(ctxt(t), "https://x.test/hook")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if reg.Secret != "whsec_abc" {
		t.Errorf("secret = %q", reg.Secret)
	}
	if body := rec.bodyFor("POST /webhooks"); !strings.Contains(body, "https://x.test/hook") {
		t.Errorf("url missing from body %q", body)
	}
}

/* ===========================================================================
 *  A full signup flow, end to end against the mock
 * ========================================================================= */

func TestTheWholeFlowAsATestWouldUseIt(t *testing.T) {
	var signedUp bool
	var mu sync.Mutex

	client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/inboxes":
			writeJSON(w, 200, `{"success":true,"address":"flow@alagen.site","expires_at":"2026-11-17 16:03:38"}`)

		case strings.HasSuffix(r.URL.Path, "/messages"):
			mu.Lock()
			done := signedUp
			mu.Unlock()
			if !done {
				writeJSON(w, 200, `{"success":true,"messages":[],"returned":0,"has_more":false,"scan_limit_reached":false}`)
				return
			}
			writeJSON(w, 200, `{"success":true,"messages":[{"id":"m9","from":"\"Example\" <no-reply@example.com>","subject":"Please confirm your email address"}]}`)

		case strings.HasSuffix(r.URL.Path, "/otp"):
			writeJSON(w, 200, `{"success":true,"message_id":"m9","code":"471902","confidence":"high"}`)

		case strings.HasSuffix(r.URL.Path, "/links"):
			writeJSON(w, 200, `{"success":true,"message_id":"m9","action_url":"https://example.com/verify?token=Xk39","confidence":"high","links":[{"url":"https://example.com/verify?token=Xk39","type":"action","score":9}]}`)

		case r.Method == http.MethodDelete:
			writeJSON(w, 200, `{"success":true,"deleted":true}`)

		default:
			t.Errorf("unexpected call: %s %s", r.Method, r.URL.RequestURI())
			writeJSON(w, 404, `{"error":"not found"}`)
		}
	})

	ctx := ctxt(t)

	inbox, cleanup, err := client.NewTestInbox(ctx)
	if err != nil {
		t.Fatalf("creating the inbox: %v", err)
	}
	defer cleanup()

	// the application under test receives the address and sends mail
	mu.Lock()
	signedUp = true
	mu.Unlock()

	code, err := client.WaitForCode(ctx, inbox.Address, &WaitOptions{
		Timeout: 10 * time.Second,
		Subject: "confirm",
	})
	if err != nil {
		t.Fatalf("waiting for the code: %v", err)
	}
	if code != "471902" {
		t.Errorf("code = %q", code)
	}

	url, err := client.WaitForActionURL(ctx, inbox.Address, &WaitOptions{Timeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("waiting for the link: %v", err)
	}
	if !strings.HasPrefix(url, "https://example.com/verify") {
		t.Errorf("action url = %q", url)
	}

	fmt.Fprintf(io.Discard, "%s %s", code, url)
}

/* ===========================================================================
 *  1.1.0: a short 429 inside a wait pauses; the newer filters
 * ========================================================================= */

func TestWaitForMessagePausesOnAShort429AndKeepsWaiting(t *testing.T) {
	var waits int
	var mu sync.Mutex
	client, rec := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/wait") {
			writeJSON(w, 200, `{"success":true,"messages":[]}`)
			return
		}
		mu.Lock()
		waits++
		n := waits
		mu.Unlock()
		if n == 1 {
			w.Header().Set("Retry-After", "1")
			writeJSON(w, 429, `{"error":"Too many concurrent wait requests."}`)
			return
		}
		writeJSON(w, 200, `{"success":true,"message":{"id":"arrived","subject":"Verify"}}`)
	})
	start := time.Now()
	msg, err := client.WaitForMessage(ctxt(t), "a@b.site", &WaitOptions{Timeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if msg.ID != "arrived" {
		t.Errorf("id = %q", msg.ID)
	}
	if time.Since(start) < 900*time.Millisecond {
		t.Errorf("did not pause for Retry-After")
	}
	if rec.count("/wait") != 2 {
		t.Errorf("expected 2 long polls, got %d", rec.count("/wait"))
	}
}

func TestWaitForMessageReturnsALong429AtOnce(t *testing.T) {
	client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/wait") {
			writeJSON(w, 200, `{"success":true,"messages":[]}`)
			return
		}
		w.Header().Set("Retry-After", "3600")
		writeJSON(w, 429, `{"error":"Daily limit reached."}`)
	})
	start := time.Now()
	_, err := client.WaitForMessage(ctxt(t), "a@b.site", &WaitOptions{Timeout: 10 * time.Second})
	if !IsRateLimited(err) {
		t.Fatalf("expected a rate-limit error, got %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("should not have waited")
	}
}

func TestTheNewerFiltersReachTheQueryAndPollTheListing(t *testing.T) {
	client, rec := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/wait") {
			t.Errorf("a filtered wait must not long-poll")
		}
		writeJSON(w, 200, `{"success":true,"messages":[{"id":"m1"}]}`)
	})
	yes, no := true, false
	_, err := client.WaitForMessage(ctxt(t), "a@b.site", &WaitOptions{
		Timeout: 5 * time.Second, To: "+signup", Body: "click", ExcludeFrom: "news",
		AttachmentType: "pdf", HasCode: &yes, HasLink: &no,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	first := strings.SplitN(rec.paths()[0], " ", 2)[1]
	parsed, _ := url.Parse(first)
	q := parsed.Query()
	for k, want := range map[string]string{"to": "+signup", "body": "click", "exclude_from": "news",
		"attachment_type": "pdf", "has_code": "true", "has_link": "false", "limit": "1"} {
		if got := q.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if _, err := client.Messages(ctxt(t), "a@b.site", &ListOptions{Order: "sideways"}); err == nil {
		t.Errorf("a bad Order should be refused before any request")
	}
}

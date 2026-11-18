# best-tempmail for Go

Disposable email inboxes for automated tests. Create a throwaway address, wait for the
email, and get the verification code or the link to click.

No dependencies outside the standard library.

```bash
go get github.com/mbilalawan926-sys/best-tempmail-go
```

```go
client := tempmail.New(tempmail.WithAPIKey(os.Getenv("BTM_API_KEY")))

inbox, cleanup, err := client.NewTestInbox(ctx)
if err != nil {
    t.Fatal(err)
}
defer cleanup()

signUp(inbox.Address)

code, err := client.WaitForCode(ctx, inbox.Address, &tempmail.WaitOptions{
    Subject: "verify",
})
if err != nil {
    t.Fatal(err)
}
submitCode(code)
```

## These are real addresses on real domains

Most email-testing services are SMTP sandboxes: you point your own application's outgoing
mail at a fake server and read it back. That cannot test a signup on a site you do not
control.

best-tempmail receives genuine internet mail at genuine public addresses, so a test can sign
up to a third-party service and complete the email verification step. If what you need is to
inspect your own app's outbound mail, a sandbox is the better tool. If you need to get
through somebody else's verification email, this is.

## Waiting, and the bug worth knowing about

`WaitForMessage` looks at what is already in the inbox before it waits for anything new, and
that ordering is the entire point.

The API's long-poll endpoint signals mail **arriving**. A message that landed before the call
started is invisible to it. In automated testing that is the normal case, not an edge case:
you create the inbox, trigger the signup, and the email often wins the race against your next
line of code. A wait that only long-polls then blocks for its whole timeout while the message
it is waiting for sits there already.

This is not hypothetical. The GitHub Action for this same API shipped with 21 passing tests
and failed on the first real email for exactly this reason, because its mock answered the long
poll whenever asked and so could not express the difference. Two tests here use a mock that
**refuses to answer the long poll at all**, and they have been checked to fail when the fix is
removed.

`WaitForMessage` also picks its strategy based on whether you filtered:

- **No filter:** the long-poll endpoint. One request covers the whole wait.
- **With a filter:** the message listing, polled, because the long poll cannot filter and
  would return the first message to arrive whether or not it is the one you want.

That second case matters more than it looks. In a real signup a welcome email frequently beats
the verification email by a second, so an unfiltered wait hands you the wrong message and the
test fails a long way from the cause. Pass `Subject` or `From`.

## The wait helpers

| Call | Returns | Use when |
|---|---|---|
| `WaitForCode` | `string` | You want the code and nothing else. Errors if no code is found |
| `WaitForOTP` | `*OTP` | You want the confidence and the scored candidates too |
| `WaitForActionURL` | `string` | You want the link to click. Errors if none scores highly enough |
| `WaitForLink` | `*Links` | You want every link, typed and scored |
| `WaitForMessage` | `*MessageSummary` | You only need to know the mail arrived |
| `Wait` | `*MessageSummary` | You specifically want the raw long poll, with no existing-mail check |

`WaitForCode` and `WaitForActionURL` treat "the message arrived but held no code or no clear
link" as an error, because a caller asking for a bare string has nowhere to put that outcome
and would otherwise type an empty string into the form under test. The structured versions
return it as data, so you can inspect `Candidates` yourself.

## Everything else

```go
// inboxes
client.CreateInbox(ctx, &tempmail.CreateInboxRequest{Username: "x", Domain: "y", LifetimeMinutes: 1440})
client.BulkCreateInboxes(ctx, &tempmail.BulkCreateRequest{Count: 25})   // paid, up to 50
client.NewTestInbox(ctx)                                                 // inbox + cleanup func
client.Inbox(ctx, address)
client.DeleteInbox(ctx, address)
client.Domains(ctx)

// messages
client.Messages(ctx, address, &tempmail.ListOptions{ /* see below */ })
client.Message(ctx, address, id)
client.DownloadAttachment(ctx, address, id, att)                         // Pro, checks the plan first
client.Attachment(ctx, address, id, 0)                                   // Pro, by raw index

// extraction, paid plans
client.OTP(ctx, address, id)
client.Links(ctx, address, id)

// account
client.Usage(ctx)                                                        // works keyless
client.Stats(ctx)
client.Health(ctx)

// webhooks, paid plans
client.RegisterWebhook(ctx, "https://you.example/hook")
client.Webhook(ctx)
client.DeleteWebhook(ctx)
tempmail.ParseWebhook(secret, header, rawBody)
```

## Attachments

Metadata comes back on every plan, so you can see what a message carries without paying for
it. `Downloadable` says whether your plan may fetch the bytes and `RequiresPlan` names what
it would take:

```go
msg, err := client.Message(ctx, address, id)
for _, att := range msg.Attachments {
    if !att.Downloadable {
        log.Printf("%s (%s, %d bytes) needs the %s plan",
            att.Filename, att.MIME, att.Size, att.RequiresPlan)
        continue
    }
    file, err := client.DownloadAttachment(ctx, address, msg.ID, att)
    // ...
}
```

`DownloadAttachment` fails before making a request when the plan forbids it, which is a
better error than a 402 that does not say which attachment it was about.

## Searching a busy inbox

Every `ListOptions` field is optional and they combine. Filtering happens on the server, so a
full inbox never has to be downloaded and sifted locally.

| Field | Notes |
|---|---|
| `Limit` | Page size, up to 200. Zero means the server default of 100 |
| `Offset` | Messages to skip, up to 5000 |
| `From` | Sender, case-insensitive substring |
| `Subject` | Subject, case-insensitive substring |
| `Query` | Full text across sender, subject and decoded body. Script and style blocks ignored |
| `Since`, `Until` | Bound the message `Date` header |
| `HasAttachments` | A `*bool`, so nil means do not filter and `&false` means filter for none |

Two fields in the response make an empty result interpretable:

- Empty with `ScanLimitReached == false` means nothing in the inbox matches, definitively.
- Empty with `ScanLimitReached == true` means the search stopped at its ceiling with the page
  unfilled, so the message may exist further back. Narrow the filter or set `Since` rather
  than paging blindly.

## Errors

Anything outside 2xx returns an `*APIError` carrying the status, the server's message, the
request id and, where the server said so, `RetryAfter` and an `Upgrade` link.

```go
switch {
case tempmail.IsRateLimited(err):     // 429, check err's RetryAfter
case tempmail.IsPaymentRequired(err): // 402, the plan does not include this
case tempmail.IsUnauthorized(err):    // 401, the key was rejected
case tempmail.IsNotFound(err):        // 404, gone, expired, or another key's
}
```

`IsNotFound` covering "belongs to another key" is deliberate on the server's part. An inbox
created with a key is private to that key, and anyone else gets 404 rather than 403, because a
403 would confirm the address exists and let someone probe for live addresses.

`DeleteInbox` and `DeleteWebhook` treat 404 as success, so a deferred cleanup cannot turn a
passing test red for tidying up after itself.

## Plus-addressing

Mail to `user+anything@domain` arrives at `user@domain`, so one inbox covers a test that
registers with several services:

```go
signUp("netflix", strings.Replace(inbox.Address, "@", "+netflix@", 1))

msg, err := client.WaitForMessage(ctx, inbox.Address, &tempmail.WaitOptions{
    From: "netflix",
})
```

Wait on the base address, not the tagged one.

## The free tier

Without a key: 3 inboxes per day per IP, and the OTP and link endpoints return 402.

That per-IP limit is the catch on a hosted CI runner, where the address is shared with an
enormous number of other jobs, so the free quota is usually spent before your workflow starts.
Pass a key from the environment.

`Usage` works without a key and reports the free tier, including how many of the three inboxes
today's IP has used, so you can check where you stand before paying for anything.

## Timeouts

The default `http.Client` here allows 90 seconds, because a single long poll holds a
connection open for up to 55. If you supply your own with `WithHTTPClient`, keep its timeout
above the longest wait you intend to make, or it will cut the wait off mid-flight and the
failure will look like a network fault.

Every call takes a `context.Context` and stops promptly when it is cancelled.

## Timestamps

The API uses two formats: RFC 3339 for message dates, and `2026-11-17 14:03:38` with a space
and no zone for inbox timestamps. `Timestamp` handles both and treats the second as UTC, which
was verified rather than assumed: an inbox created at 19:03:38 in Pakistan, UTC+05:00,
reported 14:03:38.

## Tests

```bash
go test ./...            # 47 tests against a mock, no network, no key
go test -race ./...
```

No network and no API key needed for the above.

There is also a live suite that talks to production, skipped unless a key is present:

```bash
BTM_API_KEY=btm_sk_live_... go test -v -run TestLiveAPI ./...
```

CI runs it on every push to `main`. It costs about a dozen requests and four inboxes of
quota per run, and it fails loudly rather than skipping if the key is missing, because a
"live" job that silently skips is the same failure as a test that passes because no email
arrived.

**What the live suite cannot cover,** stated here rather than left to be discovered: nothing
in it receives an email. A CI runner cannot send SMTP to the inbox, so OTP extraction, link
extraction and the already-arrived branch of `WaitForMessage` are not exercised against real
mail there. Those response shapes were captured from the live API by hand and are asserted
as verbatim fixtures in the mocked suite. Real end-to-end delivery is tested from the mail
server itself.

Every response shape in this SDK was taken from calling the live API, not from reading the
docs. That is not pedantry: the `Attachment` fields were guessed first, and the guess had
`content_type` where the API returns `mime`, and missed `index`, `downloadable` and
`requires_plan` completely.

## Licence

MIT.

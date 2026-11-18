package tempmail

// Confidence is how sure the server is about an extracted code or link.
//
// When nothing scores highly enough the server returns an empty Code or
// ActionURL rather than guessing, because a wrong code fails a test in a way
// that is very hard to trace back to its cause.
type Confidence string

const (
	ConfidenceHigh   Confidence = "high"
	ConfidenceMedium Confidence = "medium"
	ConfidenceLow    Confidence = "low"
	ConfidenceNone   Confidence = "none"
)

// LinkType classifies a link found in a message, so that the footer furniture
// cannot be mistaken for the call to action.
type LinkType string

const (
	LinkAction        LinkType = "action"
	LinkUnsubscribe   LinkType = "unsubscribe"
	LinkSocial        LinkType = "social"
	LinkLegal         LinkType = "legal"
	LinkTracking      LinkType = "tracking"
	LinkViewInBrowser LinkType = "view_in_browser"
	LinkOther         LinkType = "other"
)

// Inbox is a newly created inbox.
type Inbox struct {
	Address         string    `json:"address"`
	CreatedAt       Timestamp `json:"created_at"`
	ExpiresAt       Timestamp `json:"expires_at"`
	LifetimeMinutes int       `json:"lifetime_minutes"`

	// Note is set when the server could not honour the request exactly, most
	// often because the requested lifetime exceeded the plan's maximum. The
	// inbox is created at the maximum instead of failing, so this field is the
	// only warning that it will expire sooner than asked.
	Note string `json:"note"`
}

// InboxInfo is an existing inbox's metadata.
type InboxInfo struct {
	Address      string    `json:"address"`
	CreatedAt    Timestamp `json:"created_at"`
	ExpiresAt    Timestamp `json:"expires_at"`
	MessageCount int       `json:"message_count"`
}

// BulkResult is the outcome of creating several inboxes in one call.
type BulkResult struct {
	Count int `json:"count"`

	// QuotaCharged is how many requests the batch cost. Each inbox counts as
	// one, so a batch of 25 charges 25.
	QuotaCharged    int     `json:"quota_charged"`
	LifetimeMinutes int     `json:"lifetime_minutes"`
	Inboxes         []Inbox `json:"inboxes"`
}

// Addresses returns just the addresses, which is usually what a test fixture
// wants.
func (b *BulkResult) Addresses() []string {
	out := make([]string, 0, len(b.Inboxes))
	for _, i := range b.Inboxes {
		out = append(out, i.Address)
	}
	return out
}

// MessageSummary is a message as it appears in a listing: headers only, no body.
type MessageSummary struct {
	ID      string `json:"id"`
	From    string `json:"from"`
	Subject string `json:"subject"`

	// Date is the message's own Date header, not the time it was received.
	// A message whose Date header cannot be parsed is excluded from a dated
	// search rather than assumed to be in range.
	Date           Timestamp `json:"date"`
	HasAttachments bool      `json:"has_attachments"`
}

// Message is a full message including its body.
type Message struct {
	MessageSummary
	To          string       `json:"to"`
	Text        string       `json:"text"`
	HTML        string       `json:"html"`
	Attachments []Attachment `json:"attachments"`
}

// Attachment is an attachment's metadata, as it appears in
// Message.Attachments.
//
// Metadata is visible on every plan. Downloading the bytes needs Pro, and
// Downloadable says whether the current key may, so a caller can check rather
// than discovering the limit from a 402.
type Attachment struct {
	// Index is what Client.Attachment takes. Prefer it over the position in
	// the slice: the two agree today, but this number is the server's.
	Index int `json:"index"`

	Filename string `json:"filename"`

	// MIME is the content type, such as "application/pdf".
	MIME string `json:"mime"`

	// Size is the attachment's size in bytes.
	Size int64 `json:"size"`

	// Downloadable reports whether the current plan may fetch the bytes.
	Downloadable bool `json:"downloadable"`

	// RequiresPlan names the plan needed when Downloadable is false, such as
	// "pro".
	RequiresPlan string `json:"requires_plan"`
}

// MessageList is a page of messages plus everything needed to interpret it.
type MessageList struct {
	Address  string           `json:"address"`
	Messages []MessageSummary `json:"messages"`

	Limit    int  `json:"limit"`
	Offset   int  `json:"offset"`
	Returned int  `json:"returned"`
	HasMore  bool `json:"has_more"`

	// Scanned is how many messages were examined to build this page.
	Scanned int `json:"scanned"`

	// ScanLimitReached is true when the search stopped at its ceiling with the
	// page still unfilled.
	//
	// This is what makes an empty result interpretable. Empty with
	// ScanLimitReached false means nothing in the inbox matches, definitively.
	// Empty with it true means the match may exist further back, so narrow the
	// filter or set Since rather than paging blindly.
	ScanLimitReached bool `json:"scan_limit_reached"`
}

// OTP is an extracted verification code.
type OTP struct {
	MessageID string `json:"message_id"`

	// Code is empty when nothing scored highly enough. Check Confidence and
	// Candidates rather than trusting a low-confidence code.
	Code       string     `json:"code"`
	Confidence Confidence `json:"confidence"`

	// Candidates are the other numbers considered, with their scores, highest
	// first. Useful when Confidence is low and you want to see what the
	// extractor was weighing up.
	Candidates []OTPCandidate `json:"candidates"`
}

// OTPCandidate is one scored candidate code.
type OTPCandidate struct {
	Code  string `json:"code"`
	Score int    `json:"score"`
}

// Links holds every link in a message, and the one the message is asking the
// reader to click.
type Links struct {
	MessageID string `json:"message_id"`

	// ActionURL is the call to action, or empty when none scored highly
	// enough. It is rarely the first link in the body, which is almost always
	// the logo.
	ActionURL  string     `json:"action_url"`
	Confidence Confidence `json:"confidence"`
	Links      []Link     `json:"links"`
}

// Link is one link found in a message.
type Link struct {
	URL string `json:"url"`

	// UnwrappedURL is the real destination when URL points at a click
	// tracker, and empty otherwise. Prefer Destination over reading this
	// directly.
	UnwrappedURL string   `json:"unwrapped_url"`
	Text         string   `json:"text"`
	Type         LinkType `json:"type"`
	Score        int      `json:"score"`
}

// Destination returns the real target: the unwrapped URL where the link goes
// through a click tracker, otherwise the URL itself.
func (l Link) Destination() string {
	if l.UnwrappedURL != "" {
		return l.UnwrappedURL
	}
	return l.URL
}

// Usage is the caller's plan, quota and subscription.
type Usage struct {
	Plan   string `json:"plan"`
	Paid   bool   `json:"paid"`
	Hourly Hourly `json:"hourly"`

	// LifetimeRequests is set for keyed callers only.
	LifetimeRequests int `json:"lifetime_requests"`

	// Key and Subscription are nil for a keyless caller.
	Key          *KeyInfo      `json:"key"`
	Subscription *Subscription `json:"subscription"`

	// InboxesCreatedToday is set for keyless callers only, counting against
	// the free tier's 3 per day per IP. Nil on a paid plan, which has no daily
	// cap.
	InboxesCreatedToday *int `json:"inboxes_created_today"`

	// Upgrade links to pricing, present for keyless callers.
	Upgrade string `json:"upgrade"`
}

// Hourly is the request quota for the current hour.
type Hourly struct {
	Limit           int       `json:"limit"`
	Used            int       `json:"used"`
	Remaining       int       `json:"remaining"`
	ResetsAt        Timestamp `json:"resets_at"`
	ResetsInSeconds int       `json:"resets_in_seconds"`
}

// KeyInfo describes the API key in use. The key itself is never returned, only
// its last four characters, which is enough to tell two keys apart in a log
// without the log becoming somewhere a key leaks from.
type KeyInfo struct {
	ID         int       `json:"id"`
	LastFour   string    `json:"last_four"`
	Status     string    `json:"status"`
	CreatedAt  Timestamp `json:"created_at"`
	LastUsedAt Timestamp `json:"last_used_at"`
}

// Subscription is the paid subscription behind the key.
type Subscription struct {
	Provider      string    `json:"provider"`
	Status        string    `json:"status"`
	NeverExpires  bool      `json:"never_expires"`
	ExpiresAt     Timestamp `json:"expires_at"`
	DaysRemaining int       `json:"days_remaining"`
	GraceUntil    Timestamp `json:"grace_until"`
	InGracePeriod bool      `json:"in_grace_period"`
}

// Stats is service-wide statistics.
type Stats struct {
	ActiveInboxes       int       `json:"active_inboxes"`
	TotalInboxesCreated int       `json:"total_inboxes_created"`
	Domains             []string  `json:"domains"`
	APIVersion          string    `json:"api_version"`
	Time                Timestamp `json:"time"`
	Status              string    `json:"status"`
}

// Health is the result of a connectivity check.
type Health struct {
	Status  string    `json:"status"`
	Version string    `json:"version"`
	Time    Timestamp `json:"time"`
}

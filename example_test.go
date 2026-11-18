package tempmail_test

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	tempmail "github.com/mbilalawan926-sys/best-tempmail-go"
)

// The shape almost every test wants: an inbox of its own, deleted afterwards,
// and the verification code in one call.
func Example_signupTest() {
	client := tempmail.New(tempmail.WithAPIKey(os.Getenv("BTM_API_KEY")))
	ctx := context.Background()

	inbox, cleanup, err := client.NewTestInbox(ctx)
	if err != nil {
		log.Fatal(err)
	}
	defer cleanup()

	// ... your application signs up with inbox.Address and sends the email ...

	code, err := client.WaitForCode(ctx, inbox.Address, &tempmail.WaitOptions{
		Timeout: 45 * time.Second,
		Subject: "verify",
	})
	if err != nil {
		log.Fatal(err)
	}

	fmt.Println("the code is", code)
}

// For an email that wants a click rather than a code. ActionURL is the link the
// message is actually asking you to follow, which is rarely the first link in
// the body: that is usually the logo.
func Example_verificationLink() {
	client := tempmail.New(tempmail.WithAPIKey(os.Getenv("BTM_API_KEY")))
	ctx := context.Background()

	url, err := client.WaitForActionURL(ctx, "someone@alagen.site", nil)
	if err != nil {
		log.Fatal(err)
	}

	// follow it with whatever drives your browser
	fmt.Println("click", url)
}

// One address per worker for a suite that runs in parallel, in a single round
// trip. Requires a paid plan.
func Example_parallelFixtures() {
	client := tempmail.New(tempmail.WithAPIKey(os.Getenv("BTM_API_KEY")))

	batch, err := client.BulkCreateInboxes(context.Background(), &tempmail.BulkCreateRequest{
		Count: 8,
	})
	if err != nil {
		log.Fatal(err)
	}

	fmt.Printf("%d inboxes, %d requests of quota\n", batch.Count, batch.QuotaCharged)
	for _, address := range batch.Addresses() {
		fmt.Println(address)
	}
}

// Searching a busy inbox rather than downloading it. The scan fields are what
// make an empty result interpretable.
func Example_searching() {
	client := tempmail.New(tempmail.WithAPIKey(os.Getenv("BTM_API_KEY")))

	list, err := client.Messages(context.Background(), "someone@alagen.site", &tempmail.ListOptions{
		Query: "ORD-48812",
		Since: time.Now().Add(-24 * time.Hour),
		Limit: 20,
	})
	if err != nil {
		log.Fatal(err)
	}

	if len(list.Messages) == 0 {
		if list.ScanLimitReached {
			fmt.Println("no match yet, but the search hit its ceiling: narrow it or set Since")
		} else {
			fmt.Println("nothing in this inbox matches, definitively")
		}
		return
	}
	for _, m := range list.Messages {
		fmt.Printf("%s from %s\n", m.Subject, m.From)
	}
}

// Reacting to the specific reasons a call can be refused, instead of treating
// every error the same.
func Example_errorHandling() {
	client := tempmail.New()
	ctx := context.Background()

	_, err := client.CreateInbox(ctx, nil)
	switch {
	case err == nil:
		// carry on
	case tempmail.IsRateLimited(err):
		// The free tier allows 3 inboxes per day per IP, and on a CI runner
		// that address is shared with every other job on it.
		fmt.Println("out of quota:", err)
	case tempmail.IsPaymentRequired(err):
		fmt.Println("needs a paid plan:", err)
	case tempmail.IsUnauthorized(err):
		fmt.Println("the key was rejected:", err)
	default:
		fmt.Println("something else went wrong:", err)
	}
}

// Receiving mail by webhook instead of asking for it. The signature check is
// not optional: without it, anyone who learns this URL could post verification
// codes of their choosing.
func Example_webhookHandler() {
	secret := os.Getenv("BTM_WEBHOOK_SECRET")

	http.HandleFunc("/hooks/mail", func(w http.ResponseWriter, r *http.Request) {
		// Read the raw body first. Re-serialising a parsed object changes the
		// bytes and the signature will never match.
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "cannot read body", http.StatusBadRequest)
			return
		}

		event, err := tempmail.ParseWebhook(secret, r.Header, body)
		if err != nil {
			http.Error(w, "rejected", http.StatusBadRequest)
			return
		}

		fmt.Printf("mail for %s: %s\n", event.Address, event.Message.Subject)
		w.WriteHeader(http.StatusOK)
	})
}

// Checking how much quota is left before starting something long. This endpoint
// works without a key and reports the free tier in that case.
func Example_quota() {
	client := tempmail.New(tempmail.WithAPIKey(os.Getenv("BTM_API_KEY")))

	usage, err := client.Usage(context.Background())
	if err != nil {
		log.Fatal(err)
	}

	fmt.Printf("plan %s, %d of %d requests left this hour\n",
		usage.Plan, usage.Hourly.Remaining, usage.Hourly.Limit)

	if usage.InboxesCreatedToday != nil {
		fmt.Printf("free tier: %d of 3 inboxes used today\n", *usage.InboxesCreatedToday)
	}
}

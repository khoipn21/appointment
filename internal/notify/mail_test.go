package notify

import (
	"bytes"
	"context"
	"io"
	"net/mail"
	"net/textproto"
	"strings"
	"testing"
	"time"
)

func TestMessagesDistinguishRepeatedLocalTimes(t *testing.T) {
	// Both instants fall at 01:30 on the day London leaves summer time.
	for _, tc := range []struct {
		kind, label, zone string
		hour              int
	}{
		{"confirmed", "Planned start", "BST (UTC+01:00)", 0},
		{"rescheduled", "New planned start", "GMT (UTC+00:00)", 1},
		{"cancelled", "Previously planned start", "GMT (UTC+00:00)", 1},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			j := job{
				id: 12, kind: tc.kind, appointmentID: "be9ad214-f211-42ae-82b0-5d53c10ae6b8",
				recipient: "alex@customer.test", service: "EV check", dealership: "Riverside",
				startsAt: time.Date(2026, 10, 25, tc.hour, 30, 0, 0, time.UTC), timeZone: "Europe/London",
			}
			data, err := j.message(j.startsAt.Add(-24 * time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			msg, err := mail.ReadMessage(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			if msg.Header.Get("To") != j.recipient || !strings.Contains(msg.Header.Get("Subject"), tc.kind) {
				t.Fatalf("unexpected headers: %v", msg.Header)
			}
			body, err := io.ReadAll(msg.Body)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{
				"has been " + tc.kind, j.appointmentID, j.service, j.dealership,
				tc.label + ": Sunday, 25 October 2026 at 01:30 " + tc.zone,
			} {
				if !bytes.Contains(body, []byte(want)) {
					t.Errorf("missing %q in %q", want, body)
				}
			}
		})
	}
}

func TestUnsafeRecipientsArePermanentFailures(t *testing.T) {
	for _, recipient := range []string{
		"alex@example.com", "alex@shop.test.example.com", "missing-mailbox.test",
		"alex@example.com, sam@shop.test", "alex@shop.test\r\nBcc: sam@shop.test",
	} {
		j := job{kind: "confirmed", recipient: recipient, timeZone: "UTC"}
		if msg, err := j.message(time.Now()); msg != nil || deliveryOutcome(err) != failed {
			t.Errorf("unsafe address %q was not rejected permanently", recipient)
		}
	}
}

func TestMailpitDestination(t *testing.T) {
	for _, addr := range []string{"mailpit:1025", "127.0.0.1:1025", "[::1]:1025", "localhost:1025"} {
		if host, ok := mailpitHost(addr); !ok || host == "localhost" {
			t.Errorf("did not get a local Mailpit target for %s", addr)
		}
	}
	for _, addr := range []string{"mailpit:25", "127.0.0.1:587", "mailpit.example.com:1025", "0.0.0.0:1025", ":1025", "mailpit"} {
		if _, ok := mailpitHost(addr); ok {
			t.Errorf("accepted non-Mailpit destination %q", addr)
		}
	}
}

func TestRetryPolicy(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want outcome
	}{
		{nil, delivered},
		{&textproto.Error{Code: 550}, failed},
		{&textproto.Error{Code: 451}, retry},
		{io.ErrUnexpectedEOF, retry},
		{context.DeadlineExceeded, retry},
	} {
		if got := deliveryOutcome(tc.err); got != tc.want {
			t.Errorf("delivery outcome for %v = %s, want %s", tc.err, got, tc.want)
		}
	}
	initial, next, capped := retryDelay(1), retryDelay(2), retryDelay(100)
	if initial <= 0 || next <= initial || capped < next || capped > time.Minute || retryDelay(1000000) != capped {
		t.Errorf("expected increasing, bounded delays even after a long outage: %s, %s, %s", initial, next, capped)
	}
}

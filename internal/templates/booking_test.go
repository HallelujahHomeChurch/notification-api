package templates

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/HallelujahHomeChurch/notification-api/internal/contracts"
)

func TestBookingTransactionalMail(t *testing.T) {
	expiry := time.Now().Add(10 * time.Minute)
	for _, item := range []struct{ id, field, value, text string }{{bookingCode, "code", "012345", "012345"}, {bookingDecision, "decision", "change_rejected", "原預約維持原時段"}} {
		def, err := Resolve(item.id, "email")
		if err != nil {
			t.Fatal(err)
		}
		req := contracts.SendRequest{TemplateID: item.id, Channel: "email", Resource: contracts.Resource{Type: "resource_booking", ID: "fdf44a87-0bd3-401f-8b2a-70338667b349"}, ExpiresAt: &expiry, Payload: map[string]string{item.field: item.value}}
		if _, err = Validate(def, "account-api", req); !errors.Is(err, ErrForbiddenCaller) {
			t.Fatal("wrong caller admitted")
		}
		payload, err := Validate(def, "operations-api", req)
		if err != nil {
			t.Fatal(err)
		}
		msg, err := RenderEmail(def, "zh-Hant", "visitor@example.test", payload)
		if err != nil || !strings.Contains(msg.Body, item.text) {
			t.Fatal("expected booking email was not rendered")
		}
		req.Payload[item.field] = "unexpected"
		if _, err = Validate(def, "operations-api", req); !errors.Is(err, ErrInvalidPayload) {
			t.Fatal("invalid booking payload admitted")
		}
	}
}

func TestBookingDecisionUsesFirstPartyPortal(t *testing.T) {
	def, _ := Resolve(bookingDecision, "email")
	for _, testPortal := range []bool{false, true} {
		for _, locale := range []string{"en", "zh-Hant"} {
			for decision := range bookingDecisions {
				message, err := (EmailRenderer{BookingTestPortal: testPortal}).Render(def, locale, "member@example.test", map[string]string{"decision": decision})
				expected := "https://booking.alive.org.tw/reservations"
				if testPortal {
					expected = "https://booking-test.alive.org.tw/reservations"
				}
				if err != nil || !strings.Contains(message.Body, expected) || strings.Contains(message.Body, "?") {
					t.Fatalf("wrong portal for %s/%s", decision, locale)
				}
			}
		}
	}
}

func TestManagerRescheduleTimes(t *testing.T) {
	def, err := Resolve(bookingManager, "email")
	if err != nil {
		t.Fatal(err)
	}
	p := map[string]string{"event": "rescheduled", "resourceName": "禮堂", "previousStartsAt": "2026-12-12T00:00:00Z", "previousEndsAt": "2026-12-12T02:00:00Z", "startsAt": "2026-12-13T01:00:00Z", "endsAt": "2026-12-13T03:00:00Z"}
	m, err := RenderEmail(def, "zh-Hant", "test@example.test", p)
	if err != nil || !strings.Contains(m.Body, "原時段：2026-12-12 08:00 – 2026-12-12 10:00") || !strings.Contains(m.Body, "新時段：2026-12-13 09:00 – 2026-12-13 11:00") {
		t.Fatal(m.Body, err)
	}
	delete(p, "previousEndsAt")
	if _, err = RenderEmail(def, "zh-Hant", "test@example.test", p); !errors.Is(err, ErrInvalidPayload) {
		t.Fatal("missing previous end accepted")
	}
}

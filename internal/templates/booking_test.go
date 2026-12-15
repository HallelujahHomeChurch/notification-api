package templates

import (
	"errors"
	"maps"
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

func bookingTestPayload(id, event string) map[string]string {
	p := map[string]string{"decision": event}
	if id == bookingManager {
		p = map[string]string{"event": event, "resourceName": "Hall"}
	}
	if id == bookingManager || event == "change_requested" {
		p["startsAt"] = "2026-12-13T01:00:00Z"
		p["endsAt"] = "2026-12-13T03:00:00Z"
	}
	if event == "change_requested" || event == "rescheduled" {
		p["previousStartsAt"] = "2026-12-13T06:00:00Z"
		p["previousEndsAt"] = "2026-12-13T07:00:00Z"
	}
	return p
}

func TestBookingEventMatrix(t *testing.T) {
	expiry := time.Now().Add(time.Hour)
	for _, tc := range []struct{ id, event, zh, en string }{
		{bookingDecision, "approved", "已核准", "has been approved"},
		{bookingDecision, "rejected", "未獲核准", "was declined"},
		{bookingDecision, "change_approved", "改期已核准", "reschedule request has been approved"},
		{bookingDecision, "change_rejected", "原預約維持原時段", "keeps its previous time"},
		{bookingDecision, "requested", "預約申請待審核", "Reservation awaiting approval"},
		{bookingDecision, "auto_approved", "預約已自動核准", "Reservation automatically approved"},
		{bookingDecision, "change_requested", "改期申請待審核", "Reschedule request awaiting approval"},
		{bookingDecision, "cancelled_by_staff", "同工已取消", "cancelled by staff"},
		{bookingDecision, "expired", "預約申請已到期", "Reservation request expired"},
		{bookingDecision, "change_expired", "改期申請已到期", "Reschedule request expired"},
		{bookingDecision, "return_due", "請確認還車", "Please confirm your vehicle return"},
		{bookingDecision, "vehicle_affected", "用車預約可能受影響", "Vehicle reservation may be affected"},
		{bookingManager, "requested", "新預約待審核", "New reservation awaiting approval"},
		{bookingManager, "auto_approved", "新預約已自動核准", "New reservation automatically approved"},
		{bookingManager, "rescheduled", "預約已改期", "Reservation rescheduled"},
		{bookingManager, "cancelled", "預約已取消", "Reservation cancelled"},
		{bookingManager, "change_requested", "改期申請待審核", "Reschedule request awaiting approval"},
		{bookingManager, "vehicle_issue", "車況異常", "Vehicle issue"},
		{bookingManager, "return_unconfirmed", "尚未確認還車", "Vehicle return unconfirmed"},
	} {
		t.Run(tc.id+"/"+tc.event, func(t *testing.T) {
			def, err := Resolve(tc.id, "email")
			if err != nil {
				t.Fatal(err)
			}
			req := contracts.SendRequest{TemplateID: tc.id, Channel: "email", ExpiresAt: &expiry,
				SubjectAccountID: "30090af4-14e9-40d7-b322-a949c84b8411",
				Resource:         contracts.Resource{Type: "resource_booking", ID: "fdf44a87-0bd3-401f-8b2a-70338667b349"},
				Payload:          bookingTestPayload(tc.id, tc.event)}
			payload, err := Validate(def, "operations-api", req)
			if err != nil {
				t.Fatal(err)
			}
			for locale, want := range map[string]string{"zh-Hant": tc.zh, "en": tc.en} {
				for testPortal, url := range map[bool]string{false: "https://booking.alive.org.tw/reservations", true: "https://booking-test.alive.org.tw/reservations"} {
					m, err := (EmailRenderer{BookingTestPortal: testPortal}).Render(def, locale, "member@example.test", payload)
					if err != nil {
						t.Fatal(err)
					}
					if tc.id == bookingDecision {
						if !strings.HasSuffix(m.Body, url) || strings.Contains(m.Body, "?") {
							t.Fatalf("wrong portal for %s", locale)
						}
					} else if !strings.Contains(m.Body, "Hall") || !strings.Contains(m.Body, "2026-12-13 09:00 – 2026-12-13 11:00 (UTC+8)") {
						t.Fatalf("missing resource or time: %s", m.Body)
					}
					switch tc.event {
					case "approved", "rejected", "change_approved", "change_rejected":
						if !strings.Contains(m.Body, want) {
							t.Fatalf("unexpected decision: %s", m.Body)
						}
					default:
						if !strings.Contains(m.Subject, want) {
							t.Fatalf("unexpected subject: %s", m.Subject)
						}
					}
					if tc.event == "change_requested" {
						for _, part := range map[string][]string{
							"zh-Hant": {"原預約仍有效", "申請時段尚未保留", "原時段：2026-12-13 14:00 – 2026-12-13 15:00", "申請時段：2026-12-13 09:00 – 2026-12-13 11:00"},
							"en":      {"original reservation remains valid", "requested time is not reserved", "Original time: 2026-12-13 14:00 – 2026-12-13 15:00", "Requested time: 2026-12-13 09:00 – 2026-12-13 11:00"},
						}[locale] {
							if !strings.Contains(m.Body, part) {
								t.Fatalf("missing %q in %s", part, m.Body)
							}
						}
					}
				}
			}
			for _, field := range []string{"photo", "notes", "borrowerName", "previousStartsAt", "previousEndsAt", "startsAt", "endsAt", "resourceName"} {
				req.Payload = maps.Clone(payload)
				if _, exists := req.Payload[field]; exists {
					delete(req.Payload, field)
				} else {
					req.Payload[field] = "unexpected"
				}
				if _, err := Validate(def, "operations-api", req); !errors.Is(err, ErrInvalidPayload) {
					t.Errorf("accepted invalid field set after toggling %s", field)
				}
			}
		})
	}
}

func TestBookingRejectsInvalidPeriodsAndMisdirectedEvents(t *testing.T) {
	for _, id := range []string{bookingManager, bookingDecision} {
		def, _ := Resolve(id, "email")
		for _, field := range []string{"endsAt", "previousEndsAt"} {
			p := bookingTestPayload(id, "change_requested")
			p[field] = "2026-12-12T00:00:00Z"
			if _, err := RenderEmail(def, "en", "test@example.test", p); !errors.Is(err, ErrInvalidPayload) {
				t.Errorf("%s accepted inverted interval %s", id, field)
			}
		}
	}
	for id, event := range map[string]string{bookingManager: "return_due", bookingDecision: "vehicle_issue"} {
		def, _ := Resolve(id, "email")
		if _, err := RenderEmail(def, "en", "test@example.test", bookingTestPayload(id, event)); !errors.Is(err, ErrInvalidPayload) {
			t.Errorf("%s accepted %s", id, event)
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

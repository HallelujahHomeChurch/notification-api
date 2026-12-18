package templates

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/HallelujahHomeChurch/notification-api/internal/contracts"
	"github.com/google/uuid"
)

func TestRegistrationTemplateBoundaries(t *testing.T) {
	deadline := time.Now().Add(time.Minute)
	for _, guest := range []bool{true, false} {
		id, kind, subject, field, value, ttl := RegistrationNotice, "event_registration", uuid.NewString(), "notice", "update", 24*time.Hour
		if guest {
			id, kind, subject, field, value, ttl = RegistrationVerification, "visitor_event_registration", "", "proof", strings.Repeat("A", 43), 10*time.Minute
		}
		d, e := Resolve(id, "email")
		if e != nil || d.TTL != ttl || d.Version != 1 {
			t.Fatal("registration template")
		}
		req := contracts.SendRequest{Channel: "email", TemplateID: id, Resource: contracts.Resource{ID: uuid.NewString(), Type: kind}, SubjectAccountID: subject, Payload: map[string]string{field: value}, ExpiresAt: &deadline}
		if _, e := Validate(d, "operations-api", req); e != nil {
			t.Fatal(e)
		}
		for _, caller := range []string{"account-api", "operations-api-test", "engagement-api"} {
			if _, e := Validate(d, caller, req); !errors.Is(e, ErrForbiddenCaller) {
				t.Fatal("unexpected caller")
			}
		}
		bad := req
		if guest {
			bad.SubjectAccountID = uuid.NewString()
		} else {
			bad.SubjectAccountID = ""
		}
		if _, e := Validate(d, "operations-api", bad); !errors.Is(e, ErrInvalidPayload) {
			t.Fatal("subject mismatch")
		}
		bad = req
		bad.ExpiresAt = nil
		if _, e := Validate(d, "operations-api", bad); !errors.Is(e, ErrInvalidPayload) {
			t.Fatal("missing expiry")
		}
		bad = req
		bad.Resource.Type = "resource_booking"
		if _, e := Validate(d, "operations-api", bad); !errors.Is(e, ErrInvalidPayload) {
			t.Fatal("invalid resource")
		}
		for _, p := range []map[string]string{nil, {field: value, "body": "extra"}, {field: "https://www.alive.org.tw"}, {field: strings.Repeat("A", 42) + "B"}, {field: "\r\n"}} {
			bad = req
			bad.Payload = p
			if _, e := Validate(d, "operations-api", bad); !errors.Is(e, ErrInvalidPayload) {
				t.Fatal("invalid payload")
			}
			if _, e := RenderEmail(d, "zh-Hant", "person@example.test", p); !errors.Is(e, ErrInvalidPayload) {
				t.Fatal("invalid stored payload")
			}
		}
		for _, locale := range []string{"zh-Hant", "en"} {
			m, e := RenderEmail(d, locale, "person@example.test", req.Payload)
			if e != nil || m.Subject == "" || strings.Contains(m.Body, "https://") || strings.Contains(m.Body, req.Resource.ID) || m.HTMLBody != "" || guest && (!strings.Contains(m.Body, value) || strings.Contains(m.Subject, value)) {
				t.Fatal("registration rendering")
			}
			if !guest && locale == "zh-Hant" && m.Body != "請登入官方網站，開啟「我的報名」查看最新資訊。" {
				t.Fatal("preview changed")
			}
		}
	}
}

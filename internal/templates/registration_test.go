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

func TestAnnualFeesTemplateBoundaries(t *testing.T) {
	d, err := Resolve(AnnualFees, "email")
	if err != nil || d.Version != 1 || d.TTL != 24*time.Hour || d.DeliveryClass != DeliveryClassTransactional {
		t.Fatal("invalid fee notice definition")
	}
	if _, err := Resolve(AnnualFees, "web_push"); !errors.Is(err, ErrUnsupportedChannel) {
		t.Fatal("annual fees must be email only")
	}
	until := time.Now().Add(time.Hour)
	req := contracts.SendRequest{
		TemplateID: AnnualFees, Channel: "email", ExpiresAt: &until, SubjectAccountID: uuid.NewString(),
		Resource: contracts.Resource{Type: "event_registration", ID: uuid.NewString()},
		Payload:  map[string]string{"notice": "published"},
	}
	for _, caller := range []string{"account-api", "engagement-api", "operations-api-test"} {
		if _, err := Validate(d, caller, req); !errors.Is(err, ErrForbiddenCaller) {
			t.Fatal("unexpected caller")
		}
	}
	for _, change := range []func(*contracts.SendRequest){
		func(r *contracts.SendRequest) { r.SubjectAccountID = "" },
		func(r *contracts.SendRequest) { r.SubjectAccountID = uuid.Nil.String() },
		func(r *contracts.SendRequest) { r.SubjectAccountID = r.Resource.ID },
		func(r *contracts.SendRequest) { r.Resource.Type = "visitor_event_registration" },
		func(r *contracts.SendRequest) { r.Resource.ID = uuid.Nil.String() },
		func(r *contracts.SendRequest) { r.ExpiresAt = nil },
		func(r *contracts.SendRequest) { r.ExpiresAt = &time.Time{} },
		func(r *contracts.SendRequest) { r.EligibilityRef = &contracts.EligibilityRef{} },
	} {
		bad := req
		change(&bad)
		if _, err := Validate(d, "operations-api", bad); !errors.Is(err, ErrInvalidPayload) {
			t.Fatal("invalid annual fee reference accepted")
		}
	}
	for _, fields := range []map[string]string{
		nil, {"notice": "update"}, {"notice": "published\n"}, {"notice": "https://example.test"},
		{"notice": "reminder", "amount": "10"}, {"notice": "published", "name": "extra"},
	} {
		bad := req
		bad.Payload = fields
		if _, err := Validate(d, "operations-api", bad); !errors.Is(err, ErrInvalidPayload) {
			t.Fatal("unsafe field admitted")
		}
		if _, err := RenderEmail(d, "zh-Hant", "person@example.test", fields); !errors.Is(err, ErrInvalidPayload) {
			t.Fatal("unsafe persisted field rendered")
		}
	}
	for _, locale := range []string{"zh-Hant", "en"} {
		previous := ""
		for _, notice := range []string{"published", "reminder"} {
			req.Payload = map[string]string{"notice": notice}
			fields, err := Validate(d, "operations-api", req)
			if err != nil {
				t.Fatal(err)
			}
			m, err := RenderEmail(d, locale, "person@example.test", fields)
			if err != nil || m.HTMLBody != "" || m.Subject == "" || previous == m.Subject {
				t.Fatal("expected distinct plain text notices")
			}
			previous = m.Subject
			if strings.ContainsAny(m.Subject+m.Body, "@0123456789/") || strings.Contains(m.Subject+m.Body, "http") {
				t.Fatal("unexpected destination or amount in notice")
			}
			if locale == "zh-Hant" && (!strings.Contains(m.Body, "我的報名") || !strings.Contains(m.Body, "我已查看")) ||
				locale == "en" && !strings.Contains(m.Body, "My registrations") {
				t.Fatal("missing member navigation")
			}
		}
	}
}

//go:build integration

package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/HallelujahHomeChurch/notification-api/internal/contracts"
	"github.com/HallelujahHomeChurch/notification-api/internal/httpapi"
	"github.com/HallelujahHomeChurch/notification-api/internal/outbox"
	"github.com/HallelujahHomeChurch/notification-api/internal/providers"
	"github.com/google/uuid"
)

type bookingTestProvider struct{ mail []providers.DeliveryPayload }

func (p *bookingTestProvider) Send(_ context.Context, data providers.DeliveryPayload) (providers.ProviderReceipt, error) {
	p.mail = append(p.mail, data)
	return providers.ProviderReceipt{Provider: "smtp", AcceptedAt: time.Now()}, nil
}

func TestBookingPrivateAdmissionAndDelivery(t *testing.T) {
	db := workerTestDatabase(t)
	svc := correctionService(db)
	token := strings.Repeat("4", 64)
	api := httpapi.NewPrivateHandler(svc, nil, httpapi.PrivateCredentials{OperationsSend: token})
	legacy := httpapi.New(svc, db, []string{"operations-api"}, false)
	deadline := time.Now().UTC().Add(4 * time.Minute).Truncate(time.Microsecond)
	resource := contracts.Resource{Type: "resource_booking", ID: uuid.NewString()}
	address := "visitor@example.test"
	send := func(h http.Handler, method, path, key string, headers map[string]string, req contracts.SendRequest, want int) contracts.SendResponse {
		t.Helper()
		b, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(method, path, bytes.NewReader(b))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Idempotency-Key", key)
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("admission %s %s got %d want %d", method, path, w.Code, want)
		}
		var result contracts.SendResponse
		if err = json.NewDecoder(w.Body).Decode(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	const path = "/priv/notifications/send"
	auth := map[string]string{"X-HHC-Notification-Operations-Token": token}
	req := contracts.SendRequest{Channel: "email", Locale: "zh-Hant", Target: contracts.Target{Type: "email", Address: address}, Resource: resource, ExpiresAt: &deadline, TemplateID: "operations.booking-code", Payload: map[string]string{"code": "018579"}}
	send(api, "POST", path, "bad", nil, req, 403)
	send(legacy, "POST", path, "bad", map[string]string{"Dapr-Caller-App-Id": "operations-api"}, req, 403)
	send(api, "POST", path, "bad", map[string]string{"X-HHC-Notification-Operations-Token": token, "Dapr-Caller-App-Id": "account-api"}, req, 403)
	send(api, "GET", "/priv/notifications/"+uuid.NewString(), "bad", auth, req, 403)
	send(api, "POST", "/priv/account-cleanup", "bad", auth, req, 404)
	account := req
	account.TemplateID = "account.verify-email"
	send(api, "POST", path, "bad", auth, account, 403)
	p := &bookingTestProvider{}
	wk := New(db, p, bytes.Repeat([]byte{1}, 32))
	var queued string
	dispatch := outbox.New(db, pipelinePublisher(func(_ context.Context, _, id string) error { queued = id; return nil }))
	for _, tc := range []struct{ template, field, value, expected string }{{"operations.booking-code", "code", "018579", "018579"}, {"operations.booking-decision", "decision", "change_rejected", "https://booking.alive.org.tw/reservations"}} {
		key := uuid.NewString()
		req.TemplateID = tc.template
		req.Payload = map[string]string{tc.field: tc.value}
		first := send(api, "POST", path, key, auth, req, 202)
		replay := send(api, "POST", path, key, auth, req, 202)
		if first.Data.MessageID == "" || replay.Data.MessageID != first.Data.MessageID || !replay.Data.Replayed {
			t.Fatal("replay did not return existing receipt")
		}
		id, expires := correctionDelivery(t, db, first.Data.MessageID)
		if !deadline.Equal(expires) {
			t.Fatal("caller deadline changed")
		}
		ok, err := dispatch.DispatchOne(t.Context())
		if !ok || err != nil || id != queued {
			t.Fatal("outbox did not publish registered delivery", err)
		}
		before := len(p.mail)
		for range 2 {
			if err = wk.Process(t.Context(), &fakeMessage{id: id}); err != nil {
				t.Fatal(err)
			}
		}
		if len(p.mail) != before+1 {
			t.Fatal("duplicate provider admission")
		}
		mail := p.mail[before]
		if mail.Recipient != address || !strings.Contains(mail.Body, tc.expected) || mail.MessageID != "<"+id+"@notification.alive.org.tw>" || strings.Contains(mail.Body, resource.ID) {
			t.Fatal("wrong delivery or unexpected resource disclosure")
		}
	}
}

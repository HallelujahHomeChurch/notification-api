//go:build integration

package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/HallelujahHomeChurch/notification-api/internal/accountcleanup"
	"github.com/HallelujahHomeChurch/notification-api/internal/service"
	"github.com/HallelujahHomeChurch/notification-api/internal/store"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/HallelujahHomeChurch/notification-api/internal/contracts"
	"github.com/HallelujahHomeChurch/notification-api/internal/httpapi"
	"github.com/HallelujahHomeChurch/notification-api/internal/outbox"
	"github.com/HallelujahHomeChurch/notification-api/internal/providers"
	"github.com/HallelujahHomeChurch/notification-api/internal/retention"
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
	resource := contracts.Resource{Type: "visitor_resource_booking", ID: uuid.NewString()}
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
	eventPayload := func(event string, manager bool) map[string]string {
		p := map[string]string{"decision": event}
		if manager {
			p = map[string]string{"event": event, "resourceName": "Hall"}
		}
		if manager || event == "change_requested" {
			p["startsAt"], p["endsAt"] = "2026-12-14T03:00:00Z", "2026-12-14T04:00:00Z"
		}
		if event == "change_requested" || event == "rescheduled" {
			p["previousStartsAt"], p["previousEndsAt"] = "2026-12-13T01:00:00Z", "2026-12-13T02:00:00Z"
		}
		return p
	}
	for _, tc := range []struct {
		template string
		payload  map[string]string
		expected string
	}{
		{"operations.booking-code", map[string]string{"code": "018579"}, "018579"},
		{"operations.booking-decision", map[string]string{"decision": "change_rejected"}, "https://booking.alive.org.tw/reservations"},
		{"operations.booking-decision", eventPayload("requested", false), "審核通過前"},
		{"operations.booking-decision", eventPayload("auto_approved", false), "已自動核准"},
		{"operations.booking-decision", eventPayload("expired", false), "預約未成立"},
		{"operations.booking-decision", eventPayload("change_expired", false), "原預約維持原時段"},
		{"operations.booking-decision", eventPayload("vehicle_affected", false), "用車預約可能受影響"},
		{"operations.booking-decision", eventPayload("change_requested", false), "原預約仍有效"},
		{"operations.booking-decision", eventPayload("cancelled_by_staff", false), "同工已取消"},
		{"operations.booking-decision", eventPayload("return_due", false), "還車"},
		{"operations.booking-manager", eventPayload("rescheduled", true), "原時段：2026-12-13 09:00 – 2026-12-13 10:00 (UTC+8)\n新時段：2026-12-14 11:00 – 2026-12-14 12:00 (UTC+8)"},
		{"operations.booking-manager", eventPayload("change_requested", true), "申請時段：2026-12-14 11:00"},
		{"operations.booking-manager", eventPayload("vehicle_issue", true), "車況異常"},
		{"operations.booking-manager", eventPayload("return_unconfirmed", true), "尚未確認還車"},
	} {
		key := uuid.NewString()
		req.TemplateID = tc.template
		req.Payload = tc.payload
		if tc.template == "operations.booking-manager" {
			req.SubjectAccountID = uuid.NewString()
			req.Resource.Type = "resource_booking"
		}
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

// An account cleanup may arrive between an Operations outbox claim and its HTTP send.
// Exercising both arrival orders also covers retry after a completed erasure.
func TestBookingAccountErasureFencesLateMailAndPreservesVisitors(t *testing.T) {
	db := workerTestDatabase(t)
	ctx := t.Context()
	svc := correctionService(db)
	clean := accountcleanup.New(db, map[string][]byte{"legacy-v1": bytes.Repeat([]byte{2}, 32)})
	expiry := time.Now().UTC().Add(3 * time.Minute).Truncate(time.Microsecond)
	subject := uuid.NewString()
	req := contracts.SendRequest{TemplateID: "operations.booking-code", Channel: "email", Locale: "zh-Hant", Target: contracts.Target{Type: "email", Address: "old@example.test"}, Resource: contracts.Resource{Type: "resource_booking", ID: uuid.NewString()}, SubjectAccountID: subject, Payload: map[string]string{"code": "000012"}, ExpiresAt: &expiry}
	key := uuid.NewString()
	signed, err := svc.Send(ctx, "operations-api", key, req)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := svc.Send(ctx, "operations-api", key, req); err != nil || replay.MessageID != signed.MessageID {
		t.Fatalf("changed replay %v %v", replay, err)
	}
	other := req
	other.SubjectAccountID = uuid.NewString()
	if _, err := svc.Send(ctx, "operations-api", key, other); !errors.Is(err, service.ErrIdempotencyConflict) {
		t.Fatal("replayed another owner", err)
	}
	visitor := req
	visitor.Resource.Type = "visitor_resource_booking"
	visitor.SubjectAccountID = ""
	visitor.Target.Address = "new@example.test"
	guest, err := svc.Send(ctx, "operations-api", uuid.NewString(), visitor)
	if err != nil {
		t.Fatal(err)
	}
	result, err := clean.CleanupAccount(ctx, accountcleanup.AccountCleanupRequest{UserID: subject, Email: "new@example.test", IdempotencyKey: uuid.NewString()})
	if err != nil || result.Status != "completed" || result.RemainingCount != 0 {
		t.Fatal(result, err)
	}
	for _, id := range []string{key, uuid.NewString()} {
		if _, err = svc.Send(ctx, "operations-api", id, req); !errors.Is(err, service.ErrInvalidRequest) {
			t.Fatal("late intent accepted", err)
		}
	}
	var erased, retained bool
	if err = db.QueryRow(`SELECT (SELECT payload_purged_at IS NOT NULL AND subject_hash IS NULL FROM notification_messages WHERE id=$1),(SELECT payload_purged_at IS NULL AND resource_type='visitor_resource_booking' FROM notification_messages WHERE id=$2)`, signed.MessageID, guest.MessageID).Scan(&erased, &retained); err != nil || !erased || !retained {
		t.Fatal(erased, retained, err)
	}
	worker := New(db, &bookingTestProvider{}, bytes.Repeat([]byte{1}, 32))
	dead, _ := correctionDelivery(t, db, signed.MessageID)
	if err = worker.Process(ctx, &fakeMessage{id: dead}); err != nil {
		t.Fatal(err)
	}
}

func TestBookingProductionRateLimits(t *testing.T) {
	db := workerTestDatabase(t)
	hash := bytes.Repeat([]byte{2}, 32)
	svc := service.New(store.New(db, hash), service.Config{DataEncryptionKey: bytes.Repeat([]byte{1}, 32), HashKey: hash, RateLimits: service.DefaultRateLimits(8)})
	expiry := time.Now().UTC().Add(8 * time.Minute)
	ctx := t.Context()
	req := contracts.SendRequest{TemplateID: "operations.booking-code", Channel: "email", Locale: "zh-Hant", Target: contracts.Target{Type: "email", Address: "visitor@example.test"}, Resource: contracts.Resource{Type: "visitor_resource_booking", ID: uuid.NewString()}, Payload: map[string]string{"code": "000012"}, ExpiresAt: &expiry}
	for range 6 {
		if _, err := svc.Send(ctx, "operations-api", uuid.NewString(), req); err != nil {
			t.Fatal("valid challenge blocked", err)
		}
	}
	if _, err := svc.Send(ctx, "operations-api", uuid.NewString(), req); !errors.Is(err, service.ErrRateLimited) {
		t.Fatal("missing hourly inbox limit", err)
	}
	req.TemplateID = "operations.booking-decision"
	req.Payload = map[string]string{"decision": "approved"}
	for range 8 {
		if _, err := svc.Send(ctx, "operations-api", uuid.NewString(), req); err != nil {
			t.Fatal("valid review blocked", err)
		}
	}
	req.Target.Address = "different@example.test"
	if _, err := svc.Send(ctx, "operations-api", uuid.NewString(), req); !errors.Is(err, service.ErrRateLimited) {
		t.Fatal("missing template-wide limit", err)
	}
}

// The previous producer emitted the same content without account attribution.
type preAttributionBookingStore struct{ *store.Store }

func (s preAttributionBookingStore) Create(ctx context.Context, p store.CreateParams) (store.CreateResult, error) {
	p.ReplayOnly = false
	return s.Store.Create(ctx, p)
}

func TestBookingLegacyReceiptAdoptsCurrentSubjectOnce(t *testing.T) {
	db := workerTestDatabase(t)
	ctx := t.Context()
	keys := bytes.Repeat([]byte{2}, 32)
	previous := service.New(preAttributionBookingStore{store.New(db, keys)}, service.Config{DataEncryptionKey: bytes.Repeat([]byte{1}, 32), HashKey: keys})
	svc := correctionService(db)
	expiry := time.Now().UTC().Add(2 * time.Minute)
	for _, visitor := range []bool{false, true} {
		key := uuid.NewString()
		req := contracts.SendRequest{TemplateID: "operations.booking-decision", Channel: "email", Locale: "zh-Hant", Target: contracts.Target{Type: "email", Address: "historic@example.test"}, Resource: contracts.Resource{Type: "resource_booking", ID: uuid.NewString()}, Payload: map[string]string{"decision": "rejected"}, ExpiresAt: &expiry}
		old, err := previous.Send(ctx, "operations-api", key, req)
		if err != nil {
			t.Fatal(err)
		}
		delivery, _ := correctionDelivery(t, db, old.MessageID)
		provider := &bookingTestProvider{}
		worker := New(db, provider, bytes.Repeat([]byte{1}, 32))
		if err = worker.Process(ctx, &fakeMessage{id: delivery}); err != nil || len(provider.mail) != 0 {
			t.Fatal("unattributed booking reached provider", err)
		}
		if visitor {
			req.Resource.Type = "visitor_resource_booking"
		} else {
			req.SubjectAccountID = uuid.NewString()
		}
		for range 2 {
			res, err := svc.Send(ctx, "operations-api", key, req)
			if err != nil || res.MessageID != old.MessageID || !res.Replayed {
				t.Fatal(res, err)
			}
		}
		if _, err = db.Exec("UPDATE notification_deliveries SET next_attempt_at=clock_timestamp() WHERE id=$1", delivery); err != nil {
			t.Fatal(err)
		}
		if err = worker.Process(ctx, &fakeMessage{id: delivery}); err != nil || len(provider.mail) != 1 {
			t.Fatal("attributed receipt did not recover", err)
		}
		var isVisitor, hasSubject bool
		if err = db.QueryRow("SELECT resource_type='visitor_resource_booking',subject_hash IS NOT NULL FROM notification_messages WHERE id=$1", old.MessageID).Scan(&isVisitor, &hasSubject); err != nil || isVisitor != visitor || hasSubject == visitor {
			t.Fatal("legacy receipt lost attribution", err)
		}
		req.Resource.Type = "resource_booking"
		req.SubjectAccountID = uuid.NewString()
		if _, err = svc.Send(ctx, "operations-api", key, req); !errors.Is(err, service.ErrIdempotencyConflict) {
			t.Fatal("reassigned existing delivery", err)
		}
	}
}

func TestLegacyBookingWithChangedMailboxStaysPrivateThroughErasure(t *testing.T) {
	db := workerTestDatabase(t)
	ctx := t.Context()
	keys := bytes.Repeat([]byte{2}, 32)
	data := bytes.Repeat([]byte{1}, 32)
	previous := service.New(preAttributionBookingStore{store.New(db, keys)}, service.Config{DataEncryptionKey: data, HashKey: keys})
	expiry := time.Now().UTC().Add(time.Minute)
	old, err := previous.Send(ctx, "operations-api", uuid.NewString(), contracts.SendRequest{TemplateID: "operations.booking-decision", Channel: "email", Locale: "zh-Hant", Resource: contracts.Resource{Type: "resource_booking", ID: uuid.NewString()}, Target: contracts.Target{Type: "email", Address: "old@example.test"}, Payload: map[string]string{"decision": "approved"}, ExpiresAt: &expiry})
	if err != nil {
		t.Fatal(err)
	}
	cleanup := accountcleanup.New(db, map[string][]byte{"legacy-v1": keys})
	dsr := accountcleanup.AccountCleanupRequest{UserID: uuid.NewString(), Email: "changed@example.test", IdempotencyKey: uuid.NewString()}
	result, err := cleanup.CleanupAccount(ctx, dsr)
	if err != nil || result.Status != "pending" || result.RemainingCount != 1 {
		t.Fatal(result, err)
	}
	id, _ := correctionDelivery(t, db, old.MessageID)
	p := &bookingTestProvider{}
	if err = New(db, p, data).Process(ctx, &fakeMessage{id: id}); err != nil || len(p.mail) != 0 {
		t.Fatal("delivery with unknown account reached provider", err)
	}
	if _, err = db.Exec("UPDATE notification_messages SET expires_at=clock_timestamp() WHERE id=$1", old.MessageID); err != nil {
		t.Fatal(err)
	}
	sweep, err := retention.New(db).RunOnce(ctx)
	if err != nil || sweep.MessagesDeleted != 1 {
		t.Fatal(sweep, err)
	}
	result, err = cleanup.CleanupAccount(ctx, dsr)
	if err != nil || result.Status != "completed" || result.RemainingCount != 0 {
		t.Fatal(result, err)
	}
}

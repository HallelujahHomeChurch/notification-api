//go:build integration

package worker

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/HallelujahHomeChurch/notification-api/internal/accountcleanup"
	"github.com/HallelujahHomeChurch/notification-api/internal/contracts"
	"github.com/HallelujahHomeChurch/notification-api/internal/httpapi"
	"github.com/HallelujahHomeChurch/notification-api/internal/service"
	"github.com/HallelujahHomeChurch/notification-api/internal/store"
	"github.com/google/uuid"
)

func TestRegistrationPrivateDelivery(t *testing.T) {
	ctx := t.Context()
	db := workerTestDatabase(t)
	key := bytes.Repeat([]byte{2}, 32)
	enc := bytes.Repeat([]byte{1}, 32)
	cfg := service.Config{HashKey: key, DataEncryptionKey: enc, RateLimits: service.DefaultRateLimits(100)}
	repo := store.New(db, key)
	until := time.Now().UTC().Add(4 * time.Minute).Truncate(time.Microsecond)
	proof := strings.Repeat("A", 43)
	visitor := contracts.SendRequest{Channel: "email", TemplateID: "operations.registration-verification", Locale: "zh-Hant", Target: contracts.Target{Type: "email", Address: "visitor@example.test"}, Resource: contracts.Resource{Type: "visitor_event_registration", ID: uuid.NewString()}, Payload: map[string]string{"proof": proof}, ExpiresAt: &until}
	member := visitor
	member.TemplateID = "operations.registration-notice"
	member.Resource = contracts.Resource{Type: "event_registration", ID: uuid.NewString()}
	member.SubjectAccountID = uuid.NewString()
	member.Payload = map[string]string{"notice": "update"}
	member.Target.Address = "member@example.test"
	published := member
	published.TemplateID = "operations.annual-fees"
	published.Resource.ID = uuid.NewString()
	published.Payload = map[string]string{"notice": "published"}
	reminder := published
	reminder.Resource.ID = uuid.NewString()
	reminder.SubjectAccountID = uuid.NewString()
	reminder.Target.Address = "reminder@example.test"
	reminder.Payload = map[string]string{"notice": "reminder"}
	if _, err := service.New(repo, cfg).Send(ctx, "operations-api", uuid.NewString(), visitor); !errors.Is(err, service.ErrNotificationsDisabled) {
		t.Fatal("default admission")
	}
	cfg.RegistrationMailEnabled = true
	cfg.AnnualFeesEnabled = true
	svc := service.New(repo, cfg)
	token := strings.Repeat("4", 64)
	h := httpapi.NewPrivateHandler(svc, nil, httpapi.PrivateCredentials{OperationsSend: token})
	p := new(bookingTestProvider)
	wk := New(db, p, enc)
	for i, r := range []contracts.SendRequest{visitor, member, published, reminder} {
		raw, _ := json.Marshal(r)
		var msg string
		for attempt := range 3 {
			req := httptest.NewRequest("POST", "/priv/notifications/send", bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", r.TemplateID+":"+r.Resource.ID)
			if attempt > 0 {
				req.Header.Set("X-HHC-Notification-Operations-Token", token)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if strings.Contains(w.Body.String(), proof) || strings.Contains(w.Body.String(), "@") {
				t.Fatal("unsafe response")
			}
			if attempt == 0 {
				if w.Code != http.StatusForbidden {
					t.Fatal("unauthenticated")
				}
				continue
			}
			var out contracts.SendResponse
			if w.Code != 202 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Data.MessageID == "" || out.Data.TemplateVersion != 1 || (attempt == 2 && (out.Data.MessageID != msg || !out.Data.Replayed)) {
				t.Fatal("private admission", w.Code)
			}
			msg = out.Data.MessageID
		}
		id, expires := correctionDelivery(t, db, msg)
		if !until.Equal(expires) {
			t.Fatal("deadline")
		}
		for range 2 {
			if err := wk.Process(ctx, &fakeMessage{id: id}); err != nil {
				t.Fatal(err)
			}
		}
		if len(p.mail) != i+1 || p.mail[i].Recipient != r.Target.Address || strings.Contains(p.mail[i].Body, proof) != (i == 0) {
			t.Fatal("wrong delivery")
		}
		if r.TemplateID == "operations.annual-fees" && !strings.Contains(p.mail[i].Body, "我已查看") {
			t.Fatal("missing annual fee confirmation instructions")
		}
	}
	for i := 2; i <= 7; i++ {
		visitor.Resource.ID = uuid.NewString()
		_, err := svc.Send(ctx, "operations-api", uuid.NewString(), visitor)
		if i < 7 && err != nil || i == 7 && !errors.Is(err, service.ErrRateLimited) {
			t.Fatal("unexpected quota", i)
		}
	}
	clean := accountcleanup.New(db, map[string][]byte{"legacy-v1": key})
	if result, err := clean.CleanupAccount(ctx, accountcleanup.AccountCleanupRequest{UserID: member.SubjectAccountID, Email: visitor.Target.Address, IdempotencyKey: uuid.NewString()}); err != nil || result.Status != "completed" {
		t.Fatal("erasure")
	}
	if _, err := svc.Send(ctx, "operations-api", uuid.NewString(), member); !errors.Is(err, service.ErrInvalidRequest) {
		t.Fatal("late admission")
	}
	published.Target.Address = "changed@example.test"
	published.Resource.ID = uuid.NewString()
	if _, err := svc.Send(ctx, "operations-api", uuid.NewString(), published); !errors.Is(err, service.ErrInvalidRequest) {
		t.Fatal("annual fee notice admitted after account erasure")
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM notification_messages WHERE resource_type='visitor_event_registration' AND payload_purged_at IS NULL").Scan(&count); err != nil || count != 6 {
		t.Fatal("guest treated as member", count)
	}
}

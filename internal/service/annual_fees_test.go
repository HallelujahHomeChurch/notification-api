package service

import (
	"strings"
	"testing"
	"time"

	"github.com/HallelujahHomeChurch/notification-api/internal/contracts"
	"github.com/HallelujahHomeChurch/notification-api/internal/templates"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func annualFeesRequest() contracts.SendRequest {
	until := time.Now().UTC().Add(time.Hour)
	return contracts.SendRequest{
		TemplateID: templates.AnnualFees, Channel: "email", Locale: "zh-Hant",
		Target:           contracts.Target{Type: "email", Address: "participant@example.test"},
		Resource:         contracts.Resource{Type: "event_registration", ID: uuid.NewString()},
		SubjectAccountID: uuid.NewString(), ExpiresAt: &until,
		Payload: map[string]string{"notice": "published"},
	}
}

func TestAnnualFeesIndependentAdmission(t *testing.T) {
	annual := annualFeesRequest()
	other := annual
	other.TemplateID = templates.RegistrationNotice
	other.Payload = map[string]string{"notice": "update"}
	guest := annual
	guest.TemplateID = templates.RegistrationVerification
	guest.Resource.Type = "visitor_event_registration"
	guest.SubjectAccountID = ""
	guest.Payload = map[string]string{"proof": strings.Repeat("A", 43)}
	for _, cfg := range []Config{
		{}, {RegistrationMailEnabled: true}, {AnnualFeesEnabled: true},
		{RegistrationMailEnabled: true, AnnualFeesEnabled: true},
		{RegistrationMailEnabled: true, AnnualFeesEnabled: true, NotificationsDisabled: true},
	} {
		cfg.HashKey, cfg.DataEncryptionKey = testHashKey, testEncryptionKey
		repo := &memoryRepository{}
		svc := New(repo, cfg)
		for _, r := range []contracts.SendRequest{annual, other, guest} {
			enabled := cfg.RegistrationMailEnabled
			if r.TemplateID == templates.AnnualFees {
				enabled = cfg.AnnualFeesEnabled
			}
			before := len(repo.creates)
			_, err := svc.Send(t.Context(), "operations-api", uuid.NewString(), r)
			if enabled && !cfg.NotificationsDisabled {
				require.NoError(t, err)
				require.Len(t, repo.creates, before+1)
			} else {
				require.ErrorIs(t, err, ErrNotificationsDisabled)
				require.Len(t, repo.creates, before)
			}
		}
	}
}

func TestAnnualFeesOriginalDeadlineAndRecipient(t *testing.T) {
	repo := &memoryRepository{}
	svc := New(repo, Config{AnnualFeesEnabled: true, HashKey: testHashKey, DataEncryptionKey: testEncryptionKey, RateLimits: DefaultRateLimits(100)})
	r := annualFeesRequest()
	key := r.TemplateID + ":" + r.Resource.ID
	for _, caller := range []string{"account-api", "engagement-api"} {
		_, err := svc.Send(t.Context(), caller, key, r)
		require.ErrorIs(t, err, ErrForbiddenTemplate)
	}
	require.Empty(t, repo.creates)
	initial, err := svc.Send(t.Context(), "operations-api", key, r)
	require.NoError(t, err)
	require.False(t, initial.Replayed)
	saved := repo.creates[0]
	require.Equal(t, DefaultRateLimits(100), saved.RateLimits)
	require.Equal(t, 24*time.Hour, saved.ExpiresAfter)
	require.Equal(t, r.ExpiresAt, saved.ExpiresAt)
	require.NotEmpty(t, saved.SubjectHash)
	require.Equal(t, r.SubjectAccountID, saved.SubjectAccountID)
	require.Equal(t, r.Resource.ID, saved.ResourceID)
	retry, err := svc.Send(t.Context(), "operations-api", key, r)
	require.NoError(t, err)
	require.True(t, retry.Replayed)
	require.Equal(t, initial.MessageID, retry.MessageID)
	for _, change := range []func(*contracts.SendRequest){
		func(q *contracts.SendRequest) { q.Target.Address = "other@example.test" },
		func(q *contracts.SendRequest) { q.SubjectAccountID = uuid.NewString() },
		func(q *contracts.SendRequest) { deadline := q.ExpiresAt.Add(time.Minute); q.ExpiresAt = &deadline },
		func(q *contracts.SendRequest) { q.Payload = map[string]string{"notice": "reminder"} },
	} {
		changed := r
		change(&changed)
		_, err := svc.Send(t.Context(), "operations-api", key, changed)
		require.ErrorIs(t, err, ErrIdempotencyConflict)
	}
}

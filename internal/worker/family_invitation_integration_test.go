//go:build integration

package worker

import (
	"testing"
	"time"

	"github.com/HallelujahHomeChurch/notification-api/internal/contracts"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestFamilyInvitationAdmission(t *testing.T) {
	db := workerTestDatabase(t)
	svc := correctionService(db)
	deadline := time.Now().Add(168 * time.Hour)
	id, key := uuid.NewString(), uuid.NewString()
	req := contracts.SendRequest{TemplateID: "account.family-invitation", Channel: "email", Locale: "zh-Hant", Target: contracts.Target{Type: "email", Address: "member@example.invalid"}, Payload: map[string]string{}, Resource: contracts.Resource{Type: "account", ID: id}, SubjectAccountID: id, ExpiresAt: &deadline}
	first, err := svc.Send(t.Context(), "account-api", key, req)
	require.NoError(t, err)
	again, err := svc.Send(t.Context(), "account-api", key, req)
	require.NoError(t, err)
	require.Equal(t, first.MessageID, again.MessageID)
	_, expiry := correctionDelivery(t, db, first.MessageID)
	require.WithinDuration(t, time.Now().Add(24*time.Hour), expiry, 5*time.Second)
}

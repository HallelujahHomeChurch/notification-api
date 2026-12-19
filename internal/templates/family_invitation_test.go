package templates

import (
	"github.com/HallelujahHomeChurch/notification-api/internal/contracts"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestFamilyInvitation(t *testing.T) {
	d, err := Resolve(familyInvitation, "email")
	require.NoError(t, err)
	id := uuid.NewString()
	deadline := time.Now().Add(168 * time.Hour)
	req := contracts.SendRequest{TemplateID: d.ID, Channel: d.Channel, Resource: contracts.Resource{Type: "account", ID: id}, SubjectAccountID: id, ExpiresAt: &deadline, Payload: map[string]string{}}
	_, err = Validate(d, "account-api", req)
	require.NoError(t, err)
	for _, locale := range []string{"zh-Hant", "zh-Hans", "en", "ja", "ko"} {
		msg, err := RenderEmail(d, locale, "member@example.invalid", req.Payload)
		require.NoError(t, err)
		require.NotEmpty(t, msg.Subject)
		for _, body := range []string{msg.Body, msg.HTMLBody} {
			require.Contains(t, body, familyURL)
			require.Contains(t, body, "7")
			require.NotContains(t, body, id)
		}
	}
	_, err = Validate(d, "engagement-api", req)
	require.ErrorIs(t, err, ErrForbiddenCaller)
	for _, change := range []func(*contracts.SendRequest){func(r *contracts.SendRequest) { r.SubjectAccountID = "" }, func(r *contracts.SendRequest) { r.Resource.ID = uuid.NewString() }, func(r *contracts.SendRequest) { r.ExpiresAt = nil }, func(r *contracts.SendRequest) { r.Payload = map[string]string{"actionUrl": "https://example.invalid"} }} {
		bad := req
		change(&bad)
		_, err = Validate(d, "account-api", bad)
		require.ErrorIs(t, err, ErrInvalidPayload)
	}
}

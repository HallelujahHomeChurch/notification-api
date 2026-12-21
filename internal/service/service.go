package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"github.com/HallelujahHomeChurch/notification-api/internal/contracts"
	notificationcrypto "github.com/HallelujahHomeChurch/notification-api/internal/crypto"
	"github.com/HallelujahHomeChurch/notification-api/internal/store"
	"github.com/HallelujahHomeChurch/notification-api/internal/templates"
	"github.com/google/uuid"
)

var (
	ErrInvalidRequest        = errors.New("invalid request")
	ErrForbiddenTemplate     = errors.New("forbidden template")
	ErrIdempotencyConflict   = errors.New("idempotency conflict")
	ErrRateLimited           = errors.New("rate limited")
	ErrNotFound              = errors.New("not found")
	ErrNotificationsDisabled = errors.New("notifications disabled")
)

type RateLimitError struct {
	RetryAfter time.Duration
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("%s; retry after %s", ErrRateLimited, e.RetryAfter)
}

func (e *RateLimitError) Unwrap() error {
	return ErrRateLimited
}

type Config struct {
	EmailProvider           string
	GraphMailboxID          string
	ActiveEncryptionKeyID   string
	EncryptionKeys          map[string][]byte
	ActiveHashKeyID         string
	HashKeys                map[string][]byte
	DataEncryptionKey       []byte
	HashKey                 []byte
	NotificationsDisabled   bool
	EmailPaused             bool
	RegistrationMailEnabled bool
	AnnualFeesEnabled       bool
	RateLimits              []store.RateLimit
}

type Result struct {
	MessageID          string
	Status             contracts.MessageStatus
	TemplateVersion    int
	Replayed           bool
	FailureCode        string
	SafeToRetry        bool
	ProviderAcceptedAt *time.Time
	DeliveryOutcome    contracts.DeliveryOutcome
}

type repository interface {
	Create(context.Context, store.CreateParams) (store.CreateResult, error)
	Get(context.Context, string, string) (store.Message, error)
}

type Service struct {
	repository repository
	config     Config
}

func New(repository repository, config Config) *Service {
	if config.EmailProvider == "" {
		config.EmailProvider = "smtp"
	}
	if len(config.EncryptionKeys) == 0 && len(config.DataEncryptionKey) > 0 {
		config.ActiveEncryptionKeyID = "legacy-v1"
		config.EncryptionKeys = map[string][]byte{"legacy-v1": config.DataEncryptionKey}
	}
	if len(config.HashKeys) == 0 && len(config.HashKey) > 0 {
		config.ActiveHashKeyID = "legacy-v1"
		config.HashKeys = map[string][]byte{"legacy-v1": config.HashKey}
	}
	return &Service{repository: repository, config: config}
}

func DefaultRateLimits(daily int) []store.RateLimit {
	return []store.RateLimit{{Window: 15 * time.Minute, Maximum: 1}, {Window: 24 * time.Hour, Maximum: 5}, {Window: 24 * time.Hour, Maximum: daily, TemplateWide: true}}
}

// Admission is independent of the worker's ability to read stored versions.
func (c Config) registrationDisabled(id string) bool {
	if id == templates.AnnualFees {
		return !c.AnnualFeesEnabled
	}
	return templates.IsRegistration(id) && !c.RegistrationMailEnabled
}

func (s *Service) Send(
	ctx context.Context,
	caller string,
	idempotencyKey string,
	request contracts.SendRequest,
) (Result, error) {
	if s.config.NotificationsDisabled || s.config.registrationDisabled(request.TemplateID) {
		return Result{}, ErrNotificationsDisabled
	}
	if caller == "" || !validIdempotencyKey(idempotencyKey) {
		return Result{}, ErrInvalidRequest
	}

	definition, err := templates.Resolve(request.TemplateID, request.Channel)
	if err != nil {
		return Result{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	target, err := normalizeTarget(request.Target, definition.Channel)
	if err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(request.Resource.Type) == "" || strings.TrimSpace(request.Resource.ID) == "" {
		return Result{}, ErrInvalidRequest
	}
	if request.EligibilityRef != nil {
		if caller != "engagement-api" {
			return Result{}, ErrInvalidRequest
		}
		if _, err := uuid.Parse(request.EligibilityRef.CampaignID); err != nil {
			return Result{}, ErrInvalidRequest
		}
		if _, err := uuid.Parse(request.EligibilityRef.RecipientID); err != nil {
			return Result{}, ErrInvalidRequest
		}
	}
	if request.SubjectAccountID != "" {
		subjectID, err := uuid.Parse(request.SubjectAccountID)
		operationsSubject := caller == "operations-api" && (templates.IsBooking(request.TemplateID) && request.Resource.Type == "resource_booking" ||
			(request.TemplateID == templates.RegistrationNotice || request.TemplateID == templates.AnnualFees) && request.Resource.Type == "event_registration")
		if (caller != "account-api" && caller != "engagement-api" && !operationsSubject) || err != nil || (operationsSubject && (subjectID == uuid.Nil || subjectID.String() != request.SubjectAccountID)) || (strings.HasPrefix(request.TemplateID, "account.email-correction-") && request.SubjectAccountID != subjectID.String()) {
			return Result{}, ErrInvalidRequest
		}
		request.SubjectAccountID = subjectID.String()
	}
	if !definition.SupportedLocale[request.Locale] {
		request.Locale = "en"
	}
	request.Target.Address = target
	validatedPayload, err := templates.Validate(definition, caller, request)
	if err != nil {
		if errors.Is(err, templates.ErrForbiddenCaller) {
			return Result{}, fmt.Errorf("%w: %v", ErrForbiddenTemplate, err)
		}
		return Result{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	request.Payload = validatedPayload

	if request.ExpiresAt != nil {
		deadline := request.ExpiresAt.UTC()
		request.ExpiresAt = &deadline
	}
	canonical, err := canonicalRequest(request, definition.Version)
	if err != nil {
		return Result{}, fmt.Errorf("canonicalize notification request: %w", err)
	}
	payload, err := json.Marshal(struct {
		Locale string            `json:"locale"`
		Fields map[string]string `json:"fields"`
	}{
		Locale: request.Locale,
		Fields: validatedPayload,
	})
	if err != nil {
		return Result{}, fmt.Errorf("encode notification payload: %w", err)
	}

	messageID := uuid.NewString()
	targetCiphertext, err := notificationcrypto.EncryptWithKeyID(
		s.config.EncryptionKeys,
		s.config.ActiveEncryptionKeyID,
		[]byte(messageID+":target"),
		[]byte(target),
	)
	if err != nil {
		return Result{}, fmt.Errorf("encrypt notification target: %w", err)
	}
	payloadCiphertext, err := notificationcrypto.EncryptWithKeyID(
		s.config.EncryptionKeys,
		s.config.ActiveEncryptionKeyID,
		[]byte(messageID+":payload"),
		payload,
	)
	if err != nil {
		return Result{}, fmt.Errorf("encrypt notification payload: %w", err)
	}

	var legacyBookingHashes map[string]string
	legacyBooking := false
	if caller == "operations-api" && templates.IsBooking(request.TemplateID) {
		legacyBooking = request.Resource.Type == "resource_booking" && request.SubjectAccountID == ""
		if !legacyBooking {
			old := request
			old.SubjectAccountID = ""
			old.Resource.Type = "resource_booking"
			legacy, err := canonicalRequest(old, definition.Version)
			if err != nil {
				return Result{}, err
			}
			legacyBookingHashes = hashIdentities(s.config.HashKeys, legacy)
		}
	}
	requestHashes := hashIdentities(s.config.HashKeys, canonical)
	targetHashes := hashIdentities(s.config.HashKeys, []byte(target))
	requestHash, requestHashOK := requestHashes[s.config.ActiveHashKeyID]
	targetHash, targetHashOK := targetHashes[s.config.ActiveHashKeyID]
	if !requestHashOK || !targetHashOK {
		return Result{}, fmt.Errorf("active notification hash key is not configured")
	}
	var subjectHash, subjectHashKeyID string
	if request.SubjectAccountID != "" {
		subjectHash = notificationcrypto.Hash(s.config.HashKeys[s.config.ActiveHashKeyID], []byte("notification-account-subject:"+request.SubjectAccountID))
		subjectHashKeyID = s.config.ActiveHashKeyID
	}

	rateLimits := s.config.RateLimits
	if (templates.IsBooking(definition.ID) || definition.ID == templates.RegistrationVerification) && len(rateLimits) > 0 {
		// Operations spaces challenges one minute apart, up to six per rolling hour.
		// Its outbox may deliver those admitted challenges together after a retry.
		limits := make([]store.RateLimit, 0, len(rateLimits))
		for _, limit := range rateLimits {
			if limit.TemplateWide {
				limits = append(limits, limit)
			}
		}
		if definition.ID == "operations.booking-code" || definition.ID == templates.RegistrationVerification {
			limits = append(limits, store.RateLimit{Window: time.Hour, Maximum: 6})
		}
		rateLimits = limits
	}
	if definition.ID == "account.oauth-onboarding-code" {
		rateLimits = append([]store.RateLimit(nil), rateLimits...)
		for i, limit := range rateLimits {
			if !limit.TemplateWide && limit.Window == 15*time.Minute && limit.Maximum == 1 {
				rateLimits[i].Window = 3 * time.Minute
			}
		}
	}

	provider, graphMailboxID := "webpush", ""
	if definition.Channel == "email" {
		provider = s.config.EmailProvider
		if provider == "graph-transactional" {
			provider = "graph"
			if definition.DeliveryClass == templates.DeliveryClassBulk {
				provider = "smtp"
			}
		}
		if provider == "graph" {
			id, err := uuid.Parse(s.config.GraphMailboxID)
			if err != nil || id == uuid.Nil || id.String() != s.config.GraphMailboxID {
				return Result{}, errors.New("Graph admission requires an immutable sender mailbox ID")
			}
			graphMailboxID = id.String()
		}
	}
	replayOnly := definition.Channel == "email" && s.config.EmailPaused
	created, err := s.repository.Create(ctx, store.CreateParams{
		MessageID:           messageID,
		DeliveryID:          uuid.NewString(),
		OutboxID:            uuid.NewString(),
		Caller:              caller,
		IdempotencyKey:      idempotencyKey,
		RequestHash:         requestHash,
		RequestHashes:       requestHashes,
		EncryptionKeyID:     s.config.ActiveEncryptionKeyID,
		HashKeyID:           s.config.ActiveHashKeyID,
		TemplateID:          definition.ID,
		TemplateVersion:     definition.Version,
		Channel:             definition.Channel,
		TargetType:          request.Target.Type,
		TargetHash:          targetHash,
		TargetHashes:        targetHashes,
		SubjectHash:         subjectHash,
		SubjectHashKeyID:    subjectHashKeyID,
		SubjectAccountID:    request.SubjectAccountID,
		TargetCiphertext:    targetCiphertext,
		PayloadCiphertext:   payloadCiphertext,
		ResourceType:        request.Resource.Type,
		ResourceID:          request.Resource.ID,
		EligibilityRef:      request.EligibilityRef,
		Provider:            provider,
		GraphMailboxID:      graphMailboxID,
		ReplayOnly:          replayOnly || legacyBooking,
		LegacyBookingHashes: legacyBookingHashes,
		RateLimits:          rateLimits,
		ExpiresAfter:        definition.TTL,
		ExpiresAt:           request.ExpiresAt,
	})
	if errors.Is(err, store.ErrAdmissionPaused) {
		return Result{}, ErrNotificationsDisabled
	}
	if errors.Is(err, store.ErrSubjectErased) {
		return Result{}, ErrInvalidRequest
	}
	if err != nil {
		return Result{}, err
	}
	switch {
	case created.Conflict:
		return Result{}, ErrIdempotencyConflict
	case created.RetryAfter > 0:
		return Result{}, &RateLimitError{RetryAfter: created.RetryAfter}
	default:
		return resultFromMessage(created.Message, created.Replayed), nil
	}
}

func hashIdentities(keys map[string][]byte, value []byte) map[string]string {
	hashes := make(map[string]string, len(keys))
	for keyID, key := range keys {
		hashes[keyID] = notificationcrypto.Hash(key, value)
	}
	return hashes
}

func (s *Service) Get(ctx context.Context, caller, messageID string) (Result, error) {
	if caller == "" || messageID == "" {
		return Result{}, ErrNotFound
	}
	message, err := s.repository.Get(ctx, caller, messageID)
	if errors.Is(err, sql.ErrNoRows) {
		return Result{}, ErrNotFound
	}
	if err != nil {
		return Result{}, err
	}
	result := resultFromMessage(message, false)
	result.ProviderAcceptedAt = message.ProviderAcceptedAt
	result.DeliveryOutcome = message.DeliveryOutcome
	return result, nil
}

func canonicalRequest(request contracts.SendRequest, templateVersion int) ([]byte, error) {
	return json.Marshal(struct {
		TemplateID       string                    `json:"templateId"`
		TemplateVersion  int                       `json:"templateVersion"`
		Channel          string                    `json:"channel"`
		Target           contracts.Target          `json:"target"`
		Locale           string                    `json:"locale"`
		Payload          map[string]string         `json:"payload"`
		Resource         contracts.Resource        `json:"resource"`
		EligibilityRef   *contracts.EligibilityRef `json:"eligibilityRef,omitempty"`
		SubjectAccountID string                    `json:"subjectAccountId,omitempty"`
		ExpiresAt        *time.Time                `json:"expiresAt,omitempty"`
	}{
		TemplateID:       request.TemplateID,
		TemplateVersion:  templateVersion,
		Channel:          request.Channel,
		Target:           request.Target,
		Locale:           request.Locale,
		Payload:          request.Payload,
		Resource:         request.Resource,
		EligibilityRef:   request.EligibilityRef,
		SubjectAccountID: request.SubjectAccountID,
		ExpiresAt:        request.ExpiresAt,
	})
}

func normalizeEmail(value string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(value))
	parsed, err := mail.ParseAddress(normalized)
	if err != nil || parsed.Address != normalized {
		return "", fmt.Errorf("%w: invalid email", ErrInvalidRequest)
	}
	return normalized, nil
}

func normalizeTarget(target contracts.Target, channel string) (string, error) {
	switch {
	case channel == "email" && target.Type == "email":
		return normalizeEmail(target.Address)
	case channel == "web_push" && target.Type == "web_push":
		return normalizeWebPushSubscription(target.Address)
	default:
		return "", ErrInvalidRequest
	}
}

func normalizeWebPushSubscription(value string) (string, error) {
	var subscription struct {
		Endpoint string `json:"endpoint"`
		Keys     struct {
			P256dh string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
	}
	decoder := json.NewDecoder(strings.NewReader(value))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&subscription); err != nil {
		return "", ErrInvalidRequest
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return "", ErrInvalidRequest
	}
	endpoint, err := url.Parse(subscription.Endpoint)
	if err != nil || endpoint.Scheme != "https" || endpoint.Host == "" || endpoint.User != nil ||
		strings.TrimSpace(subscription.Keys.P256dh) == "" || strings.TrimSpace(subscription.Keys.Auth) == "" {
		return "", ErrInvalidRequest
	}
	normalized, err := json.Marshal(subscription)
	if err != nil {
		return "", fmt.Errorf("%w: invalid web push subscription", ErrInvalidRequest)
	}
	return string(normalized), nil
}

func validIdempotencyKey(value string) bool {
	if len(value) < 1 || len(value) > 200 {
		return false
	}
	for _, character := range []byte(value) {
		if character < 0x21 || character > 0x7e {
			return false
		}
	}
	return true
}

func resultFromMessage(message store.Message, replayed bool) Result {
	return Result{
		MessageID:       message.ID,
		Status:          message.Status,
		TemplateVersion: message.TemplateVersion,
		Replayed:        replayed,
		FailureCode:     message.FailureCode,
		SafeToRetry:     message.SafeToRetry,
	}
}

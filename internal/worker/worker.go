package worker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/HallelujahHomeChurch/notification-api/internal/contracts"
	notificationcrypto "github.com/HallelujahHomeChurch/notification-api/internal/crypto"
	"github.com/HallelujahHomeChurch/notification-api/internal/providers"
	"github.com/HallelujahHomeChurch/notification-api/internal/queue"
	"github.com/HallelujahHomeChurch/notification-api/internal/telemetry"
	"github.com/HallelujahHomeChurch/notification-api/internal/templates"
	"github.com/google/uuid"
)

const (
	leaseDuration  = 60 * time.Second
	sendTimeout    = 45 * time.Second
	releaseTimeout = 5 * time.Second
	maxAttempts    = 5

	statusQueued       = string(contracts.DeliveryStatusQueued)
	statusSending      = string(contracts.DeliveryStatusSending)
	statusSent         = string(contracts.DeliveryStatusSent)
	statusFailed       = string(contracts.DeliveryStatusFailed)
	statusDeadLettered = string(contracts.DeliveryStatusDeadLettered)
	statusSuppressed   = string(contracts.DeliveryStatusSuppressed)
)

var ErrLeaseLost = errors.New("delivery lease lost")

type claim struct {
	UnattributedBooking    bool
	DeliveryID             string
	GraphMailboxID         string
	Provider               string
	MessageID              string
	TemplateID             string
	TemplateVersion        int
	Channel                string
	Attempt                int
	FailureCount           int
	EncryptionKeyID        string
	TargetCiphertext       []byte
	PayloadCiphertext      []byte
	EligibilityRef         *contracts.EligibilityRef
	EligibilityCampaignID  string
	EligibilityRecipientID string
}

type claimResult struct {
	Status  string
	Claimed bool
	Claim   claim
	session *deliverySession
}

type repository interface {
	claim(context.Context, string, time.Duration) (claimResult, error)
	markSent(context.Context, claim, providers.ProviderReceipt) error
	markRetry(context.Context, claim, string, time.Duration, string) error
	markFailed(context.Context, claim, string) error
	markDeadLettered(context.Context, claim, string) error
	markSuppressed(context.Context, claim, string) error
	release(context.Context, claim) error
}

type fencedClaimer interface {
	claimFenced(context.Context, string, time.Duration) (claimResult, func() error, error)
}

type Worker struct {
	emailRenderer   templates.EmailRenderer
	emailPaused     bool
	graphProvider   providers.Provider
	email           *emailPolicy
	repository      repository
	providers       map[string]providers.Provider
	keys            map[string][]byte
	retryDelay      func(int) time.Duration
	newID           func() string
	resolveTemplate func(string, int, string) (templates.Definition, error)
	eligibility     interface {
		Check(context.Context, contracts.EligibilityRef) (bool, error)
	}
}

func (w *Worker) WithBookingTestPortal(enabled bool) *Worker {
	w.emailRenderer.BookingTestPortal = enabled
	return w
}

func (w *Worker) WithGraphEmailProvider(provider providers.Provider) *Worker {
	w.graphProvider = provider
	return w
}

func (w *Worker) WithEmailPaused(paused bool) *Worker {
	w.emailPaused = paused
	return w
}

func (w *Worker) WithEligibilityChecker(checker interface {
	Check(context.Context, contracts.EligibilityRef) (bool, error)
}) *Worker {
	w.eligibility = checker
	return w
}

func New(db *sql.DB, provider providers.Provider, encryptionKey []byte) *Worker {
	return newWorker(postgresStore{db: db}, provider, encryptionKey)
}

func NewWithKeyring(db *sql.DB, provider providers.Provider, keys map[string][]byte) *Worker {
	return newWorkerWithKeyring(postgresStore{db: db}, provider, keys)
}

func NewWithProviders(db *sql.DB, configured map[string]providers.Provider, keys map[string][]byte) *Worker {
	return newWorkerWithProviders(postgresStore{db: db}, configured, keys)
}

func newWorker(repository repository, provider providers.Provider, encryptionKey []byte) *Worker {
	return newWorkerWithKeyring(
		repository,
		provider,
		map[string][]byte{"legacy-v1": encryptionKey},
	)
}

func newWorkerWithKeyring(
	repository repository,
	provider providers.Provider,
	keys map[string][]byte,
) *Worker {
	return newWorkerWithProviders(repository, map[string]providers.Provider{"email": provider}, keys)
}

func newWorkerWithProviders(
	repository repository,
	configured map[string]providers.Provider,
	keys map[string][]byte,
) *Worker {
	return &Worker{
		repository:      repository,
		providers:       configured,
		keys:            keys,
		retryDelay:      retryDelay,
		newID:           uuid.NewString,
		resolveTemplate: templates.ResolveVersion,
	}
}

func (w *Worker) Process(ctx context.Context, message queue.BrokerMessage) error {
	if err := w.validateEmailDatabase(); err != nil {
		return err
	}
	var (
		result       claimResult
		err          error
		releaseFence func() error
	)
	if fenced, ok := w.repository.(fencedClaimer); ok {
		result, releaseFence, err = fenced.claimFenced(ctx, message.DeliveryID(), leaseDuration)
	} else {
		result, err = w.repository.claim(ctx, message.DeliveryID(), leaseDuration)
	}
	if err != nil {
		return fmt.Errorf("claim delivery: %w", err)
	}
	if !result.Claimed {
		if result.Status == statusFailed || result.Status == statusDeadLettered || result.Status == "" {
			return message.DeadLetter(ctx, terminalReason(result.Status))
		}
		return message.Complete(ctx)
	}

	claimed := result.Claim
	if releaseFence != nil {
		fenceHeld := true
		release := func() error {
			if !fenceHeld {
				return nil
			}
			fenceHeld = false
			return releaseFence()
		}
		defer func() { _ = release() }()
		execution := w
		if result.session != nil {
			execution = result.session.bind(w)
		}
		return execution.processClaim(ctx, message, claimed, release, w.repository.release)
	}
	return w.processClaim(ctx, message, claimed, func() error { return nil }, w.repository.release)
}

func (w *Worker) processClaim(ctx context.Context, message queue.BrokerMessage, claimed claim, releaseFence func() error, releaseLease func(context.Context, claim) error) error {
	leaseHeld := true
	defer func() {
		if leaseHeld {
			_ = releaseFence()
			releaseCtx, cancel := context.WithTimeout(context.Background(), releaseTimeout)
			defer cancel()
			_ = releaseLease(releaseCtx, claimed)
		}
	}()

	// Older prelaunch booking envelopes did not distinguish anonymous visitors
	// from accounts. Only a matching, attributed Operations replay can release
	// one for delivery; ordinary expiry still applies while it is held.
	if claimed.UnattributedBooking {
		if err := w.repository.markRetry(ctx, claimed, "booking_attribution_required", time.Minute, w.newID()); err != nil {
			return err
		}
		leaseHeld = false
		return message.Complete(ctx)
	}
	if claimed.Channel == "email" && w.email != nil {
		if err := w.email.observe(ctx, claimed); err != nil {
			return err
		}
	}
	if w.emailPaused && claimed.Channel == "email" {
		// A message already in Service Bus is durably returned to the paused outbox.
		if err := w.repository.markRetry(ctx, claimed, "email_paused", 30*time.Second, w.newID()); err != nil {
			return err
		}
		leaseHeld = false
		return message.Complete(ctx)
	}
	useGraph := claimed.Channel == "email" && claimed.Provider == "graph" && w.graphProvider != nil
	if claimed.Channel == "email" && !useGraph && w.graphProvider != nil && w.providers["email"] == nil {
		if err := w.repository.markRetry(ctx, claimed, "legacy_provider_disabled", 5*time.Minute, w.newID()); err != nil {
			return err
		}
		leaseHeld = false
		return message.Complete(ctx)
	}
	payload, err := w.render(claimed)
	if err != nil {
		if errors.Is(err, notificationcrypto.ErrKeyNotConfigured) {
			return fmt.Errorf("render delivery: %w", err)
		}
		if transitionErr := w.repository.markFailed(ctx, claimed, "invalid_payload"); transitionErr != nil {
			return errors.Join(fmt.Errorf("render delivery: %w", err), transitionErr)
		}
		leaseHeld = false
		return message.DeadLetter(ctx, "invalid_payload")
	}

	if claimed.EligibilityRef != nil {
		if w.eligibility == nil {
			return errors.New("delivery eligibility checker is not configured")
		}
		eligibilityCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		allowed, eligibilityErr := w.eligibility.Check(eligibilityCtx, *claimed.EligibilityRef)
		cancel()
		if eligibilityErr != nil || !allowed {
			finishCtx, finish := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
			defer finish()
			if eligibilityErr != nil {
				if claimed.FailureCount+1 < maxAttempts {
					if err := w.repository.markRetry(finishCtx, claimed, "eligibility_unavailable", w.retryDelay(claimed.Attempt), w.newID()); err != nil {
						return errors.Join(eligibilityErr, err)
					}
					leaseHeld = false
					return message.Complete(finishCtx)
				}
				if err := w.repository.markDeadLettered(finishCtx, claimed, "eligibility_unavailable"); err != nil {
					return errors.Join(eligibilityErr, err)
				}
				leaseHeld = false
				return message.DeadLetter(finishCtx, "eligibility_unavailable")
			} else if err := w.repository.markSuppressed(finishCtx, claimed, "eligibility_revoked"); err != nil {
				return err
			}
			leaseHeld = false
			return message.Complete(finishCtx)
		}
	}

	provider, providerOK := w.providers[claimed.Channel]
	if useGraph {
		if w.email == nil {
			return errors.New("Graph delivery requires an email budget")
		}
		// Bind the Graph policy to this delivery session without modifying the legacy policy.
		scoped, policy := *w, *w.email
		policy.provider = "graph"
		scoped.email = &policy
		w = &scoped
		provider, providerOK = w.graphProvider, true
	}
	var providerErr error
	var prepared func(context.Context) (providers.ProviderReceipt, error)
	graph, canPrepareGraph := provider.(interface {
		SenderMailboxID() string
		Prepare(context.Context, providers.DeliveryPayload) (func(context.Context) (providers.ProviderReceipt, error), error)
	})
	graphBudget := claimed.Channel == "email" && w.email != nil && w.email.provider == "graph"
	if canPrepareGraph || graphBudget {
		if !canPrepareGraph || !graphBudget {
			return errors.New("Graph delivery requires a prepared provider and its email budget")
		}
		if claimed.GraphMailboxID == "" || claimed.GraphMailboxID != graph.SenderMailboxID() {
			if err := w.repository.markDeadLettered(ctx, claimed, "provider_mismatch"); err != nil {
				return err
			}
			leaseHeld = false
			return message.DeadLetter(ctx, "provider_mismatch")
		}
		prepareCtx, cancel := context.WithTimeout(ctx, sendTimeout)
		prepared, providerErr = graph.Prepare(prepareCtx, payload)
		cancel()
		if providerErr == nil && prepared == nil {
			return errors.New("Graph preparation did not return a submission")
		}
	}

	var releaseGraph func()
	defer func() {
		if releaseGraph != nil {
			releaseGraph()
		}
	}()
	if providerErr == nil && claimed.Channel == "email" && w.email != nil {
		var delay time.Duration
		graph := w.email.provider == "graph"
		if graph {
			var err error
			releaseGraph, err = w.email.lockGraphMailbox(ctx)
			if err != nil {
				return err
			}
			if releaseGraph == nil {
				delay = graphSendInterval
			}
		}
		var gateErr error
		if delay == 0 {
			delay, gateErr = w.email.begin(ctx, claimed)
		}
		if errors.Is(gateErr, errEmailSuppressed) {
			if err := w.repository.markSuppressed(ctx, claimed, "technical_suppression"); err != nil {
				return err
			}
			leaseHeld = false
			return message.Complete(ctx)
		}
		if errors.Is(gateErr, errEmailProviderMismatch) {
			if err := w.repository.markDeadLettered(ctx, claimed, "provider_mismatch"); err != nil {
				return err
			}
			leaseHeld = false
			return message.DeadLetter(ctx, "provider_mismatch")
		}
		if errors.Is(gateErr, errEmailAlreadyAccepted) {
			receipt, err := w.email.acceptedReceipt(ctx, claimed)
			if err != nil {
				return err
			}
			if err = w.repository.markSent(ctx, claimed, receipt); err != nil {
				return err
			}
			leaseHeld = false
			return message.Complete(ctx)
		}
		if errors.Is(gateErr, errEmailAcceptanceUnknown) {
			if err := w.repository.markFailed(ctx, claimed, "acceptance_unknown"); err != nil {
				return err
			}
			leaseHeld = false
			return message.DeadLetter(ctx, "acceptance_unknown")
		}
		if gateErr != nil {
			return gateErr
		}
		if graph && delay == 0 {
			allowed, err := w.email.confirmGraphPermit(ctx, claimed)
			if err != nil {
				return err
			}
			if !allowed {
				delay = graphSendInterval
			}
		}
		if delay > 0 {
			if err := w.repository.markRetry(ctx, claimed, "rate_limited", delay, w.newID()); err != nil {
				return err
			}
			leaseHeld = false
			return message.Complete(ctx)
		}
	}
	var receipt providers.ProviderReceipt
	if providerErr == nil {
		if !providerOK {
			return fmt.Errorf("provider for channel %q is not configured", claimed.Channel)
		}
		providerCtx, cancel := context.WithTimeout(ctx, sendTimeout)
		providerStarted := time.Now()
		if prepared == nil {
			receipt, providerErr = provider.Send(providerCtx, payload)
		} else {
			receipt, providerErr = prepared(providerCtx)
		}
		telemetry.RecordOutcome(providerCtx, "provider", 0, time.Since(providerStarted), providerErr != nil)
		cancel()
		if claimed.Channel == "email" && w.email != nil {
			finishCtx, finish := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
			recordErr := w.email.finish(finishCtx, claimed, receipt, providerErr)
			finish()
			if recordErr != nil {
				return fmt.Errorf("persist email attempt: %w", recordErr)
			}
			if releaseGraph != nil {
				releaseGraph()
				releaseGraph = nil
			}
		}
	}
	if providerErr == nil {
		finishCtx, finish := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
		defer finish()
		if err := w.repository.markSent(finishCtx, claimed, receipt); err != nil {
			return fmt.Errorf("mark delivery sent: %w", err)
		}
		leaseHeld = false
		return message.Complete(finishCtx)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	kind, retryable, retryAfter := classifyProviderError(providerErr)
	if claimed.Channel == "email" && campaignEmail(claimed) && kind == providers.ErrorAcceptanceUnknown {
		if err := w.repository.markFailed(ctx, claimed, "acceptance_unknown"); err != nil {
			return err
		}
		leaseHeld = false
		return message.DeadLetter(ctx, "acceptance_unknown")
	}
	canRetry := claimed.FailureCount+1 < maxAttempts
	if claimed.Channel == "email" && kind == providers.ErrorRateLimited {
		canRetry = true
	}
	if retryable && canRetry {
		if retryAfter <= 0 {
			retryAfter = w.retryDelay(claimed.Attempt)
		}
		if err := w.repository.markRetry(
			ctx,
			claimed,
			string(kind),
			retryAfter,
			w.newID(),
		); err != nil {
			return fmt.Errorf("schedule delivery retry: %w", err)
		}
		leaseHeld = false
		return message.Complete(ctx)
	}

	if retryable {
		err = w.repository.markDeadLettered(ctx, claimed, string(kind))
	} else {
		err = w.repository.markFailed(ctx, claimed, string(kind))
	}
	if err != nil {
		return fmt.Errorf("mark delivery terminal: %w", err)
	}
	leaseHeld = false
	return message.DeadLetter(ctx, string(kind))
}

func (w *Worker) render(claimed claim) (providers.DeliveryPayload, error) {
	target, err := notificationcrypto.DecryptWithKeyID(
		w.keys,
		claimed.EncryptionKeyID,
		[]byte(claimed.MessageID+":target"),
		claimed.TargetCiphertext,
	)
	if err != nil {
		return providers.DeliveryPayload{}, err
	}
	payload, err := notificationcrypto.DecryptWithKeyID(
		w.keys,
		claimed.EncryptionKeyID,
		[]byte(claimed.MessageID+":payload"),
		claimed.PayloadCiphertext,
	)
	if err != nil {
		return providers.DeliveryPayload{}, err
	}
	var envelope struct {
		Locale string            `json:"locale"`
		Fields map[string]string `json:"fields"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return providers.DeliveryPayload{}, err
	}
	definition, err := w.resolveTemplate(
		claimed.TemplateID,
		claimed.TemplateVersion,
		claimed.Channel,
	)
	if err != nil {
		return providers.DeliveryPayload{}, err
	}
	switch claimed.Channel {
	case "email":
		email, err := w.emailRenderer.Render(definition, envelope.Locale, string(target), envelope.Fields)
		if err != nil {
			return providers.DeliveryPayload{}, err
		}
		return providers.DeliveryPayload{
			Recipient: email.To, Subject: email.Subject, Body: email.Body, HTMLBody: email.HTMLBody,
			DeliveryID:      claimed.DeliveryID,
			MessageID:       fmt.Sprintf("<%s@notification.alive.org.tw>", claimed.DeliveryID),
			ListUnsubscribe: email.ListUnsubscribe, OneClickUnsubscribe: email.OneClickUnsubscribe,
		}, nil
	case "web_push":
		push, err := templates.RenderWebPush(definition, envelope.Locale, string(target), envelope.Fields)
		if err != nil {
			return providers.DeliveryPayload{}, err
		}
		return providers.DeliveryPayload{
			Recipient: push.Target, Title: push.Title, Body: push.Body,
			ClickBehavior: push.ClickBehavior, ActionURL: push.ActionURL,
		}, nil
	default:
		return providers.DeliveryPayload{}, fmt.Errorf("unsupported delivery channel %q", claimed.Channel)
	}
}

func classifyProviderError(err error) (providers.ErrorKind, bool, time.Duration) {
	var providerErr *providers.ProviderError
	if !errors.As(err, &providerErr) {
		return providers.ErrorTemporary, true, 0
	}
	switch providerErr.Kind {
	case providers.ErrorTemporary, providers.ErrorRateLimited, providers.ErrorAcceptanceUnknown:
		return providerErr.Kind, true, providerErr.RetryAfter
	case providers.ErrorPermanent, providers.ErrorInvalidEndpoint, providers.ErrorSuppressed:
		return providerErr.Kind, false, 0
	default:
		return providers.ErrorPermanent, false, 0
	}
}

func retryDelay(attempt int) time.Duration {
	delay := time.Minute
	for current := 1; current < attempt && delay < time.Hour; current++ {
		delay *= 2
	}
	if delay > time.Hour {
		return time.Hour
	}
	return delay
}

func terminalReason(status string) string {
	if status == "" {
		return "delivery_not_found"
	}
	return status
}

var legacyCampaignKey = regexp.MustCompile(`^campaign:([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}):(?:user|recipient):([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})(?::retry:[0-9]+)?$`)

// Older queued campaign messages predate explicit eligibility references.
// Only Engagement's fixed machine key can opt into the same private endpoint.
func legacyCampaignEligibility(caller, key string) *contracts.EligibilityRef {
	if caller != "engagement-api" {
		return nil
	}
	parts := legacyCampaignKey.FindStringSubmatch(key)
	if len(parts) != 3 {
		return nil
	}
	return &contracts.EligibilityRef{CampaignID: parts[1], RecipientID: parts[2]}
}

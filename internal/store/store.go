package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/HallelujahHomeChurch/notification-api/internal/contracts"
	notificationcrypto "github.com/HallelujahHomeChurch/notification-api/internal/crypto"
	"github.com/jackc/pgx/v5/pgconn"
)

type Message struct {
	ID                 string
	Caller             string
	RequestHash        string
	HashKeyID          string
	TemplateVersion    int
	Status             contracts.MessageStatus
	FailureCode        string
	SafeToRetry        bool
	ProviderAcceptedAt *time.Time
	DeliveryOutcome    contracts.DeliveryOutcome
}

type RateLimit struct {
	Window       time.Duration
	Maximum      int
	TemplateWide bool
}

type CreateParams struct {
	LegacyBookingHashes map[string]string
	MessageID           string
	DeliveryID          string
	OutboxID            string
	Caller              string
	IdempotencyKey      string
	RequestHash         string
	RequestHashes       map[string]string
	EncryptionKeyID     string
	HashKeyID           string
	TemplateID          string
	TemplateVersion     int
	Channel             string
	TargetType          string
	TargetHash          string
	TargetHashes        map[string]string
	SubjectHash         string
	SubjectHashKeyID    string
	SubjectAccountID    string
	TargetCiphertext    []byte
	PayloadCiphertext   []byte
	ResourceType        string
	ResourceID          string
	EligibilityRef      *contracts.EligibilityRef
	Provider            string
	GraphMailboxID      string
	ReplayOnly          bool
	RateLimits          []RateLimit
	ExpiresAfter        time.Duration
	ExpiresAt           *time.Time
}

type CreateResult struct {
	Message    Message
	Replayed   bool
	Conflict   bool
	RetryAfter time.Duration
}

var ErrSubjectErased = errors.New("notification account subject erased")
var ErrAdmissionPaused = errors.New("notification admission paused")

func eligibilityCampaignID(ref *contracts.EligibilityRef) any {
	if ref == nil {
		return nil
	}
	return ref.CampaignID
}

func eligibilityRecipientID(ref *contracts.EligibilityRef) any {
	if ref == nil {
		return nil
	}
	return ref.RecipientID
}

type row interface {
	Scan(...any) error
}

type queryer interface {
	QueryRowContext(context.Context, string, ...any) row
}

type transaction interface {
	queryer
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	Commit() error
	Rollback() error
}

type database interface {
	queryer
	BeginTx(context.Context, *sql.TxOptions) (transaction, error)
}

type sqlDatabase struct {
	db *sql.DB
}

func (db sqlDatabase) BeginTx(ctx context.Context, options *sql.TxOptions) (transaction, error) {
	tx, err := db.db.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return sqlTransaction{tx: tx}, nil
}

func (db sqlDatabase) QueryRowContext(ctx context.Context, query string, args ...any) row {
	return db.db.QueryRowContext(ctx, query, args...)
}

type sqlTransaction struct {
	tx *sql.Tx
}

func (tx sqlTransaction) QueryRowContext(ctx context.Context, query string, args ...any) row {
	return tx.tx.QueryRowContext(ctx, query, args...)
}

func (tx sqlTransaction) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return tx.tx.ExecContext(ctx, query, args...)
}

func (tx sqlTransaction) Commit() error {
	return tx.tx.Commit()
}

func (tx sqlTransaction) Rollback() error {
	return tx.tx.Rollback()
}

type Store struct {
	exposeDeliveryEvidence bool
	db                     database
	hashKeys               map[string][]byte
}

func New(db *sql.DB, hashKey []byte) *Store {
	return newStore(sqlDatabase{db: db}, hashKey)
}

func NewWithHashKeys(db *sql.DB, hashKeys map[string][]byte) *Store {
	return newStoreWithHashKeys(sqlDatabase{db: db}, hashKeys)
}

func ValidateKeyReferences(
	ctx context.Context,
	db *sql.DB,
	encryptionKeys map[string][]byte,
	hashKeys map[string][]byte,
) error {
	rows, err := db.QueryContext(ctx, `
		SELECT 'encryption', encryption_key_id
		FROM notification_messages
		WHERE payload_purged_at IS NULL
		GROUP BY encryption_key_id
		UNION ALL
		SELECT 'hash', hash_key_id
		FROM notification_messages
		GROUP BY hash_key_id
		UNION ALL
		SELECT 'hash', subject_hash_key_id
		FROM notification_messages
		WHERE subject_hash_key_id IS NOT NULL
		GROUP BY subject_hash_key_id
		UNION SELECT 'hash',hash_key_id FROM notification_email_suppressions
		UNION SELECT 'hash',jsonb_object_keys(target_hashes) FROM notification_messages
		UNION SELECT 'encryption',encryption_key_id FROM notification_email_feedback_cursors WHERE encryption_key_id IS NOT NULL`)
	if err != nil {
		return fmt.Errorf("read notification key references: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, keyID string
		if err := rows.Scan(&kind, &keyID); err != nil {
			return fmt.Errorf("scan notification key reference: %w", err)
		}
		keys := hashKeys
		if kind == "encryption" {
			keys = encryptionKeys
		}
		if keys != nil {
			if _, ok := keys[keyID]; !ok {
				return fmt.Errorf("notification %s key %q is still referenced", kind, keyID)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate notification key references: %w", err)
	}
	return nil
}

func newStore(db database, hashKey []byte) *Store {
	return newStoreWithHashKeys(db, map[string][]byte{"legacy-v1": hashKey})
}

func newStoreWithHashKeys(db database, hashKeys map[string][]byte) *Store {
	return &Store{db: db, hashKeys: hashKeys}
}

func (s *Store) Create(ctx context.Context, params CreateParams) (CreateResult, error) {
	if params.HashKeyID == "" {
		if _, ok := s.hashKeys["legacy-v1"]; !ok {
			return CreateResult{}, fmt.Errorf("notification hash key ID is required")
		}
		params.HashKeyID = "legacy-v1"
	}
	if params.EncryptionKeyID == "" {
		params.EncryptionKeyID = "legacy-v1"
	}
	if params.RequestHashes == nil {
		params.RequestHashes = map[string]string{params.HashKeyID: params.RequestHash}
	}
	if params.TargetHashes == nil {
		params.TargetHashes = map[string]string{params.HashKeyID: params.TargetHash}
	}
	if params.ExpiresAfter <= 0 {
		params.ExpiresAfter = 15 * time.Minute
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return CreateResult{}, fmt.Errorf("begin notification intent: %w", err)
	}
	defer tx.Rollback()
	if params.SubjectAccountID != "" {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "notification-account-subject:"+params.SubjectAccountID); err != nil {
			return CreateResult{}, fmt.Errorf("lock notification account subject: %w", err)
		}
		digest := sha256.Sum256([]byte("notification-account-cleanup:" + params.SubjectAccountID))
		var erased bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM account_cleanup_operations WHERE subject_ref=$1)`, fmt.Sprintf("%x", digest)).Scan(&erased); err != nil {
			return CreateResult{}, fmt.Errorf("check notification account erasure: %w", err)
		}
		if erased {
			return CreateResult{}, ErrSubjectErased
		}
	}

	if _, err := tx.ExecContext(
		ctx,
		`SELECT pg_advisory_xact_lock(hashtextextended($1,0))`,
		idempotencyLockKey(params.Caller, params.IdempotencyKey),
	); err != nil {
		return CreateResult{}, fmt.Errorf("lock notification idempotency key: %w", err)
	}

	existing, err := findByIdempotency(ctx, tx, params.Caller, params.IdempotencyKey)
	switch {
	case err == nil:
		if old, ok := params.LegacyBookingHashes[existing.HashKeyID]; ok && old == existing.RequestHash && old != params.RequestHashes[existing.HashKeyID] {
			// Upgrade only the same normalized legacy intent. After this change,
			// replay as another account or as a visitor has a different fingerprint.
			result, err := tx.ExecContext(ctx, `UPDATE notification_messages SET request_hash=$2,subject_hash=$3,subject_hash_key_id=$4,resource_type=$5 WHERE id=$1 AND subject_hash IS NULL AND caller_app_id='operations-api' AND resource_type='resource_booking' AND payload_purged_at IS NULL`, existing.ID, params.RequestHashes[existing.HashKeyID], nullString(params.SubjectHash), nullString(params.SubjectHashKeyID), params.ResourceType)
			if err != nil {
				return CreateResult{}, err
			}
			changed, err := result.RowsAffected()
			if err != nil {
				return CreateResult{}, err
			}
			if changed == 1 {
				if err = tx.Commit(); err != nil {
					return CreateResult{}, err
				}
				existing.RequestHash = params.RequestHashes[existing.HashKeyID]
			}
		}
		return resolveExisting(existing, params.RequestHashes)
	case !errors.Is(err, sql.ErrNoRows):
		return CreateResult{}, fmt.Errorf("find notification intent: %w", err)
	}

	if params.ReplayOnly {
		return CreateResult{}, ErrAdmissionPaused
	}
	retryAfter, err := s.applyRateLimits(ctx, tx, params)
	if err != nil {
		return CreateResult{}, err
	}
	if retryAfter > 0 {
		return CreateResult{RetryAfter: retryAfter}, nil
	}

	if _, err := tx.ExecContext(ctx, `
			INSERT INTO notification_messages (
				id, caller_app_id, idempotency_key, request_hash, template_id, template_version,
				channel, target_type, target_hash, target_ciphertext, payload_ciphertext,
				resource_type, resource_id, eligibility_campaign_id, eligibility_recipient_id, encryption_key_id, hash_key_id,
				subject_hash, subject_hash_key_id, expires_at, status, email_history_complete,target_hashes
			) VALUES (
				$1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,
				LEAST(clock_timestamp()+($20::bigint*interval '1 microsecond'),$21::timestamptz),'queued',true,$22::jsonb
			)`,
		params.MessageID, params.Caller, params.IdempotencyKey, params.RequestHash,
		params.TemplateID, params.TemplateVersion, params.Channel, params.TargetType,
		params.TargetHash, params.TargetCiphertext, params.PayloadCiphertext,
		params.ResourceType, params.ResourceID, eligibilityCampaignID(params.EligibilityRef), eligibilityRecipientID(params.EligibilityRef), params.EncryptionKeyID, params.HashKeyID,
		nullString(params.SubjectHash), nullString(params.SubjectHashKeyID),
		params.ExpiresAfter.Microseconds(), params.ExpiresAt, encodeTargetHashes(params.Channel, params.TargetHashes),
	); err != nil {
		if isUniqueViolation(err) {
			_ = tx.Rollback()
			return s.resolveUniqueRace(ctx, params)
		}
		return CreateResult{}, fmt.Errorf("insert notification message: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO notification_deliveries (
			id, message_id, channel, provider, status, graph_mailbox_id
		) VALUES ($1,$2,$3,$4,'queued',NULLIF($5,'')::uuid)`,
		params.DeliveryID, params.MessageID, params.Channel, params.Provider, params.GraphMailboxID,
	); err != nil {
		return CreateResult{}, fmt.Errorf("insert notification delivery: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO notification_outbox (id, delivery_id, status)
		VALUES ($1,$2,'pending')`,
		params.OutboxID, params.DeliveryID,
	); err != nil {
		return CreateResult{}, fmt.Errorf("insert notification outbox: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return CreateResult{}, fmt.Errorf("commit notification intent: %w", err)
	}
	return CreateResult{
		Message: Message{
			ID:              params.MessageID,
			Caller:          params.Caller,
			RequestHash:     params.RequestHash,
			HashKeyID:       params.HashKeyID,
			TemplateVersion: params.TemplateVersion,
			Status:          contracts.MessageStatusQueued,
		},
	}, nil
}

func nullString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// WithDeliveryEvidence enables the optional caller-scoped status fields.
func (s *Store) WithDeliveryEvidence(enabled bool) *Store {
	s.exposeDeliveryEvidence = enabled
	return s
}

func (s *Store) Get(ctx context.Context, caller, messageID string) (Message, error) {
	var message Message
	err := s.db.QueryRowContext(ctx, `
			SELECT m.id, m.caller_app_id, m.request_hash, m.hash_key_id, m.template_version, m.status,
				COALESCE(latest.last_error_code, ''),
    m.channel='email' AND m.email_history_complete AND m.status IN ('failed','dead_lettered') AND m.expires_at>clock_timestamp() AND m.payload_purged_at IS NULL AND octet_length(m.target_ciphertext)>0 AND octet_length(m.payload_ciphertext)>0
    AND NOT EXISTS(SELECT 1 FROM notification_deliveries d WHERE d.message_id=m.id AND (d.status NOT IN ('failed','dead_lettered') OR d.attempt_count<>(SELECT count(*) FROM notification_email_attempts a WHERE a.delivery_id=d.id)))
    AND EXISTS(SELECT 1 FROM notification_email_attempts a JOIN notification_deliveries d ON d.id=a.delivery_id WHERE d.message_id=m.id AND a.outcome='rejected')
    AND NOT EXISTS(SELECT 1 FROM notification_email_attempts a JOIN notification_deliveries d ON d.id=a.delivery_id WHERE d.message_id=m.id AND a.outcome IN ('started','unknown','accepted')),
				CASE WHEN $3 THEN (SELECT a.provider_accepted_at FROM notification_email_attempts a
				 WHERE a.delivery_id=latest.id AND a.outcome='accepted' ORDER BY a.attempt DESC LIMIT 1) END,
				CASE
				 WHEN NOT $3 OR m.channel<>'email' THEN ''
				 WHEN EXISTS(SELECT 1 FROM notification_email_delivery_events e WHERE e.delivery_id=latest.id AND e.outcome='bounced')
				   OR EXISTS(SELECT 1 FROM notification_email_feedback f WHERE f.delivery_id=latest.id AND f.event_type='hard_bounce') THEN 'bounced'
				 WHEN EXISTS(SELECT 1 FROM notification_email_delivery_events e WHERE e.delivery_id=latest.id AND e.outcome='delivered')
				   OR EXISTS(SELECT 1 FROM notification_email_feedback f WHERE f.delivery_id=latest.id AND f.event_type='delivery') THEN 'delivered'
				 WHEN m.status='sent' OR latest.last_error_code='acceptance_unknown' THEN 'unknown'
				 ELSE ''
				END
			FROM notification_messages m
			LEFT JOIN LATERAL (
				SELECT d.id,d.last_error_code FROM notification_deliveries d
				WHERE d.message_id=m.id ORDER BY d.updated_at DESC LIMIT 1
			) latest ON true
			WHERE m.id=$1 AND m.caller_app_id=$2`,
		messageID, caller, s.exposeDeliveryEvidence,
	).Scan(
		&message.ID,
		&message.Caller,
		&message.RequestHash,
		&message.HashKeyID,
		&message.TemplateVersion,
		&message.Status,
		&message.FailureCode,
		&message.SafeToRetry,
		&message.ProviderAcceptedAt,
		&message.DeliveryOutcome,
	)
	return message, err
}

func (s *Store) applyRateLimits(ctx context.Context, tx transaction, params CreateParams) (time.Duration, error) {
	if len(params.RateLimits) == 0 {
		return 0, nil
	}
	var databaseNow time.Time
	if err := tx.QueryRowContext(ctx, `SELECT CURRENT_TIMESTAMP`).Scan(&databaseNow); err != nil {
		return 0, fmt.Errorf("read database clock: %w", err)
	}
	keyIDs := make([]string, 0, len(s.hashKeys))
	for keyID := range s.hashKeys {
		keyIDs = append(keyIDs, keyID)
	}
	sort.Strings(keyIDs)
	for _, limit := range params.RateLimits {
		if limit.Window < time.Second || limit.Window%time.Second != 0 || limit.Maximum <= 0 {
			return 0, fmt.Errorf("invalid rate limit")
		}
		windowSeconds := int64(limit.Window / time.Second)
		windowStart := time.Unix(databaseNow.Unix()/windowSeconds*windowSeconds, 0).UTC()
		expiresAt := windowStart.Add(limit.Window)
		for _, keyID := range keyIDs {
			targetHash, ok := params.TargetHashes[keyID]
			if !ok {
				return 0, fmt.Errorf("target hash key %q is missing", keyID)
			}
			key := rateBucketKey(
				s.hashKeys[keyID],
				params.Caller,
				params.TemplateID,
				targetHash,
				limit,
				windowStart,
			)
			var count, retryAfterSeconds int64
			if err := tx.QueryRowContext(ctx, `
				INSERT INTO notification_rate_limits (bucket_key, count, expires_at)
			VALUES ($1,1,$2)
			ON CONFLICT (bucket_key) DO UPDATE
			SET count=notification_rate_limits.count+1,
			    expires_at=EXCLUDED.expires_at
			RETURNING count,
			          GREATEST(
			              CEIL(EXTRACT(EPOCH FROM (expires_at-clock_timestamp()))),
			              1
			          )::bigint`,
				key, expiresAt,
			).Scan(&count, &retryAfterSeconds); err != nil {
				return 0, fmt.Errorf("apply notification rate limit: %w", err)
			}
			if count > int64(limit.Maximum) {
				return time.Duration(retryAfterSeconds) * time.Second, nil
			}
		}
	}
	return 0, nil
}

func (s *Store) resolveUniqueRace(ctx context.Context, params CreateParams) (CreateResult, error) {
	message, err := findByIdempotency(ctx, s.db, params.Caller, params.IdempotencyKey)
	if err != nil {
		return CreateResult{}, fmt.Errorf("resolve notification idempotency race: %w", err)
	}
	return resolveExisting(message, params.RequestHashes)
}

func findByIdempotency(ctx context.Context, query queryer, caller, idempotencyKey string) (Message, error) {
	var message Message
	err := query.QueryRowContext(ctx, `
		SELECT id, caller_app_id, request_hash, hash_key_id, template_version, status
		FROM notification_messages
		WHERE caller_app_id=$1 AND idempotency_key=$2`,
		caller, idempotencyKey,
	).Scan(
		&message.ID,
		&message.Caller,
		&message.RequestHash,
		&message.HashKeyID,
		&message.TemplateVersion,
		&message.Status,
	)
	return message, err
}

func resolveExisting(message Message, requestHashes map[string]string) (CreateResult, error) {
	requestHash, ok := requestHashes[message.HashKeyID]
	if !ok {
		return CreateResult{}, fmt.Errorf("notification hash key %q is not configured", message.HashKeyID)
	}
	if message.RequestHash != requestHash {
		return CreateResult{Conflict: true}, nil
	}
	return CreateResult{Message: message, Replayed: true}, nil
}

func idempotencyLockKey(caller, idempotencyKey string) string {
	sum := sha256.Sum256([]byte(caller + "\x00" + idempotencyKey))
	return fmt.Sprintf("%x", sum)
}

func rateBucketKey(
	hashKey []byte,
	caller string,
	templateID string,
	targetHash string,
	limit RateLimit,
	windowStart time.Time,
) string {
	if limit.TemplateWide {
		targetHash = ""
	}
	value := strings.Join([]string{
		caller,
		templateID,
		targetHash,
		strconv.FormatInt(int64(limit.Window/time.Second), 10),
		strconv.FormatInt(windowStart.Unix(), 10),
	}, "\x00")
	return notificationcrypto.Hash(hashKey, []byte(value))
}

func isUniqueViolation(err error) bool {
	var postgresError *pgconn.PgError
	return errors.As(err, &postgresError) && postgresError.Code == "23505"
}

func encodeTargetHashes(channel string, hashes map[string]string) string {
	if channel != "email" {
		return "{}"
	}
	data, _ := json.Marshal(hashes)
	return string(data)
}

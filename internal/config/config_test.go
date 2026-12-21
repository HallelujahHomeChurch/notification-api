package config

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/HallelujahHomeChurch/notification-api/internal/providers"
)

func TestGraphRuntimeControlsAreIndependent(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("NOTIFICATION_GRAPH_DAILY_BUDGET", "unused")
	t.Setenv("NOTIFICATION_GRAPH_WORKER_ENABLED", "")
	cfg, err := Load()
	if err != nil || cfg.GraphWorkerEnabled || cfg.EmailProvider != "smtp" {
		t.Fatalf("disabled Graph: enabled=%v provider=%q error=%v", cfg.GraphWorkerEnabled, cfg.EmailProvider, err)
	}

	api := validProductionModeConfig("api")
	api.EmailProvider = "graph"
	if err := api.Validate("api"); err == nil {
		t.Fatal("Graph admission accepted missing mailbox pin")
	}
	api.Graph.SenderUserID = "11111111-1111-4111-8111-111111111111"
	if err := api.Validate("api"); err != nil {
		t.Fatalf("admission should only need the immutable mailbox ID: %v", err)
	}
	api.GraphWorkerEnabled = true
	if err := api.Validate("api"); err == nil {
		t.Fatal("API accepted Graph worker identity mode")
	}

	worker := validProductionModeConfig("worker")
	worker.EmailProvider = "graph"
	if err := worker.Validate("worker"); err == nil {
		t.Fatal("worker accepted Graph as replacement for legacy pins")
	}
	worker.EmailProvider = "smtp"
	worker.GraphWorkerEnabled = true
	worker.Graph = providers.GraphConfig{
		SenderUserID: api.Graph.SenderUserID, ManagedIdentityClientID: "22222222-2222-4222-8222-222222222222",
		From: "sender@example.test",
	}
	if err := worker.Validate("worker"); err == nil {
		t.Fatal("worker accepted missing Graph daily budget")
	}
	worker.GraphDailyBudget = 10
	worker.GraphDailyReserve = 1
	if err := worker.Validate("worker"); err != nil {
		t.Fatalf("named Graph sender with approved budget: %v", err)
	}
}

func TestGraphTransactionalAdmissionMode(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("EMAIL_PROVIDER", "graph-transactional")
	cfg, err := Load()
	if err != nil || cfg.EmailProvider != "graph-transactional" {
		t.Fatalf("split admission config: provider=%q error=%v", cfg.EmailProvider, err)
	}
	api := validProductionModeConfig("api")
	api.EmailProvider = cfg.EmailProvider
	if err := api.Validate("api"); err == nil || !strings.Contains(err.Error(), "NOTIFICATION_GRAPH_SENDER_MAILBOX_ID") {
		t.Fatalf("missing mailbox validation: %v", err)
	}
	api.Graph.SenderUserID = "11111111-1111-4111-8111-111111111111"
	if err := api.Validate("api"); err != nil {
		t.Fatal(err)
	}
	worker := validProductionModeConfig("worker")
	worker.EmailProvider = cfg.EmailProvider
	if err := worker.Validate("worker"); err == nil {
		t.Fatal("worker accepted an API-only admission mode")
	}
}

func TestGraphOnlyWorkerDoesNotRequireSMTP(t *testing.T) {
	cfg := validProductionModeConfig("worker")
	cfg.EmailProvider = "graph"
	cfg.SMTPAddr, cfg.SMTPFrom = "", ""
	cfg.GraphWorkerEnabled = true
	cfg.GraphDailyBudget = 1000
	cfg.Graph = providers.GraphConfig{
		SenderUserID: "11111111-1111-4111-8111-111111111111", ManagedIdentityClientID: "22222222-2222-4222-8222-222222222222",
		From: "sender@example.test",
	}
	if err := cfg.Validate("worker"); err != nil {
		t.Fatalf("Graph-only worker with no SMTP settings: %v", err)
	}
	cfg.GraphWorkerEnabled = false
	if err := cfg.Validate("worker"); err == nil {
		t.Fatal("Graph-only worker accepted disabled Graph transport")
	}
}

func TestGraphWorkerLoadsReplyTo(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("NOTIFICATION_GRAPH_WORKER_ENABLED", "true")
	t.Setenv("NOTIFICATION_GRAPH_REPLY_TO", "support@example.test")
	cfg, err := Load()
	if err != nil || cfg.Graph.ReplyTo != "support@example.test" {
		t.Fatalf("Graph Reply-To = %q, err = %v", cfg.Graph.ReplyTo, err)
	}
}

func TestEmailPauseDefaultsOff(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("NOTIFICATION_EMAIL_PAUSED", "")
	cfg, err := Load()
	if err != nil || cfg.EmailPaused {
		t.Fatalf("default email pause = %v, %v", cfg.EmailPaused, err)
	}
	t.Setenv("NOTIFICATION_EMAIL_PAUSED", "true")
	cfg, err = Load()
	if err != nil || !cfg.EmailPaused {
		t.Fatalf("configured email pause = %v, %v", cfg.EmailPaused, err)
	}
	t.Setenv("NOTIFICATION_EMAIL_PAUSED", "typo")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "NOTIFICATION_EMAIL_PAUSED") {
		t.Fatalf("invalid email pause = %v", err)
	}
}

func TestDeliveryEvidenceConfigDefaultsOff(t *testing.T) {
	clearConfigEnv(t)
	for _, tc := range []struct {
		value string
		want  bool
	}{
		{"", false},
		{"true", true},
	} {
		t.Setenv("NOTIFICATION_STATUS_DELIVERY_EVIDENCE", tc.value)
		cfg, err := Load()
		if err != nil || cfg.ExposeDeliveryEvidence != tc.want {
			t.Fatalf("Load delivery evidence = %v, %v", cfg.ExposeDeliveryEvidence, err)
		}
	}
}

func TestLoadParsesVersionedKeyrings(t *testing.T) {
	clearConfigEnv(t)
	encryptionV1 := base64.StdEncoding.EncodeToString(make([]byte, 32))
	encryptionV2 := base64.StdEncoding.EncodeToString(make([]byte, 32))
	t.Setenv("NOTIFICATION_ACTIVE_ENCRYPTION_KEY_ID", "enc-v2")
	t.Setenv("NOTIFICATION_ENCRYPTION_KEYS_JSON", fmt.Sprintf(
		`{"legacy-v1":%q,"enc-v2":%q}`, encryptionV1, encryptionV2,
	))
	t.Setenv("NOTIFICATION_ACTIVE_HASH_KEY_ID", "hash-v2")
	t.Setenv("NOTIFICATION_HASH_KEYS_JSON",
		`{"legacy-v1":"01234567890123456789012345678901","hash-v2":"abcdefghijklmnopqrstuvwxyz012345"}`)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.ActiveEncryptionKeyID != "enc-v2" || len(cfg.EncryptionKeys) != 2 {
		t.Fatalf("encryption keyring = %q %#v", cfg.ActiveEncryptionKeyID, cfg.EncryptionKeys)
	}
	if cfg.ActiveHashKeyID != "hash-v2" || len(cfg.HashKeys) != 2 {
		t.Fatalf("hash keyring = %q %#v", cfg.ActiveHashKeyID, cfg.HashKeys)
	}
	if !reflect.DeepEqual(cfg.DataEncryptionKey, cfg.EncryptionKeys["enc-v2"]) {
		t.Fatal("DataEncryptionKey does not preserve the active key for current callers")
	}
	if !reflect.DeepEqual(cfg.HashKey, cfg.HashKeys["hash-v2"]) {
		t.Fatal("HashKey does not preserve the active key for current callers")
	}
}

func TestLoadMapsLegacyKeysToLegacyV1(t *testing.T) {
	clearConfigEnv(t)
	encryptionKey := make([]byte, 32)
	hashKey := "01234567890123456789012345678901"
	t.Setenv("NOTIFICATION_DATA_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(encryptionKey))
	t.Setenv("NOTIFICATION_HASH_KEY", hashKey)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.ActiveEncryptionKeyID != "legacy-v1" ||
		!reflect.DeepEqual(cfg.EncryptionKeys["legacy-v1"], encryptionKey) {
		t.Fatalf("legacy encryption keyring = %q %#v", cfg.ActiveEncryptionKeyID, cfg.EncryptionKeys)
	}
	if cfg.ActiveHashKeyID != "legacy-v1" ||
		string(cfg.HashKeys["legacy-v1"]) != hashKey {
		t.Fatalf("legacy hash keyring = %q %#v", cfg.ActiveHashKeyID, cfg.HashKeys)
	}
}

func TestLoadRequiresLegacyAndVersionedKeysToMatch(t *testing.T) {
	clearConfigEnv(t)
	legacyEncryption := base64.StdEncoding.EncodeToString(make([]byte, 32))
	differentEncryption := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	t.Setenv("NOTIFICATION_DATA_ENCRYPTION_KEY", legacyEncryption)
	t.Setenv("NOTIFICATION_ACTIVE_ENCRYPTION_KEY_ID", "legacy-v1")
	t.Setenv("NOTIFICATION_ENCRYPTION_KEYS_JSON", fmt.Sprintf(`{"legacy-v1":%q}`, differentEncryption))
	t.Setenv("NOTIFICATION_HASH_KEY", "01234567890123456789012345678901")
	t.Setenv("NOTIFICATION_ACTIVE_HASH_KEY_ID", "legacy-v1")
	t.Setenv("NOTIFICATION_HASH_KEYS_JSON", `{"legacy-v1":"abcdefghijklmnopqrstuvwxyz012345"}`)

	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "must match") {
		t.Fatalf("Load() error = %v, want legacy/keyring mismatch", err)
	}

	t.Setenv("NOTIFICATION_ENCRYPTION_KEYS_JSON", fmt.Sprintf(`{"legacy-v1":%q}`, legacyEncryption))
	_, err = Load()
	if err == nil || !strings.Contains(err.Error(), "NOTIFICATION_HASH_KEY must match") {
		t.Fatalf("Load() error = %v, want hash legacy/keyring mismatch", err)
	}
}

func TestLoadRejectsInvalidKeyrings(t *testing.T) {
	validEncryption := base64.StdEncoding.EncodeToString(make([]byte, 32))
	validHash := "01234567890123456789012345678901"
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{
			name: "duplicate encryption id",
			env: map[string]string{
				"NOTIFICATION_ACTIVE_ENCRYPTION_KEY_ID": "v1",
				"NOTIFICATION_ENCRYPTION_KEYS_JSON":     fmt.Sprintf(`{"v1":%q,"v1":%q}`, validEncryption, validEncryption),
			},
			want: "duplicate key ID",
		},
		{
			name: "empty encryption id",
			env: map[string]string{
				"NOTIFICATION_ACTIVE_ENCRYPTION_KEY_ID": "v1",
				"NOTIFICATION_ENCRYPTION_KEYS_JSON":     fmt.Sprintf(`{"":%q}`, validEncryption),
			},
			want: "empty key ID",
		},
		{
			name: "missing active encryption id",
			env: map[string]string{
				"NOTIFICATION_ACTIVE_ENCRYPTION_KEY_ID": "v2",
				"NOTIFICATION_ENCRYPTION_KEYS_JSON":     fmt.Sprintf(`{"v1":%q}`, validEncryption),
			},
			want: "active key",
		},
		{
			name: "invalid encryption base64",
			env: map[string]string{
				"NOTIFICATION_ACTIVE_ENCRYPTION_KEY_ID": "v1",
				"NOTIFICATION_ENCRYPTION_KEYS_JSON":     `{"v1":"not-base64"}`,
			},
			want: "base64",
		},
		{
			name: "wrong encryption length",
			env: map[string]string{
				"NOTIFICATION_ACTIVE_ENCRYPTION_KEY_ID": "v1",
				"NOTIFICATION_ENCRYPTION_KEYS_JSON":     fmt.Sprintf(`{"v1":%q}`, base64.StdEncoding.EncodeToString(make([]byte, 31))),
			},
			want: "32 bytes",
		},
		{
			name: "duplicate hash id",
			env: map[string]string{
				"NOTIFICATION_ACTIVE_HASH_KEY_ID": "v1",
				"NOTIFICATION_HASH_KEYS_JSON":     fmt.Sprintf(`{"v1":%q,"v1":%q}`, validHash, validHash),
			},
			want: "duplicate key ID",
		},
		{
			name: "short hash key",
			env: map[string]string{
				"NOTIFICATION_ACTIVE_HASH_KEY_ID": "v1",
				"NOTIFICATION_HASH_KEYS_JSON":     `{"v1":"short"}`,
			},
			want: "at least 32 bytes",
		},
		{
			name: "incomplete versioned config",
			env: map[string]string{
				"NOTIFICATION_ACTIVE_HASH_KEY_ID": "v1",
			},
			want: "must be set together",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			clearConfigEnv(t)
			for key, value := range test.env {
				t.Setenv(key, value)
			}
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Load() error = %v, want containing %q", err, test.want)
			}
		})
	}
}

func TestLoadProductionRejectsMissingDatabaseURL(t *testing.T) {
	setProductionEnv(t)
	t.Setenv("DATABASE_URL", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if err := cfg.Validate("api"); err == nil {
		t.Fatal("Validate(api) error = nil, want missing DATABASE_URL rejected")
	}
}

func TestLoadProductionRejectsMemoryQueue(t *testing.T) {
	setProductionEnv(t)
	t.Setenv("QUEUE_DRIVER", "memory")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if err := cfg.Validate("api"); err == nil {
		t.Fatal("Validate(api) error = nil, want memory queue rejected")
	}
}

func TestLoadProductionRejectsMissingProvider(t *testing.T) {
	setProductionEnv(t)
	t.Setenv("SMTP_ADDR", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if err := cfg.Validate("worker"); err == nil {
		t.Fatal("Validate(worker) error = nil, want missing SMTP provider rejected")
	}
}

func TestLoadDevelopmentAllowsServiceBusConnectionString(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("ENVIRONMENT", "development")
	t.Setenv("QUEUE_DRIVER", "servicebus")
	t.Setenv("SERVICEBUS_CONNECTION_STRING", "Endpoint=sb://localhost/;SharedAccessKeyName=RootManageSharedAccessKey;SharedAccessKey=local")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.ServiceBusConnectionString == "" {
		t.Fatal("Load() did not retain the development Service Bus connection string")
	}
}

func TestLoadDevelopmentRejectsMemoryQueue(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("ENVIRONMENT", "development")
	t.Setenv("DATABASE_URL", "postgres://notification:password@localhost:5432/notification")
	t.Setenv("NOTIFICATION_ALLOWED_CALLERS", "account-api")
	t.Setenv("NOTIFICATION_DATA_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	t.Setenv("NOTIFICATION_HASH_KEY", "01234567890123456789012345678901")
	t.Setenv("QUEUE_DRIVER", "memory")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if err := cfg.Validate("api"); err == nil {
		t.Fatal("Validate(api) error = nil, want unsupported memory queue rejected")
	}
}

func TestLoadParsesAllowedCallers(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("NOTIFICATION_ALLOWED_CALLERS", " account-api, hhc-web-api ,account-api ")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := []string{"account-api", "hhc-web-api"}
	if !reflect.DeepEqual(cfg.AllowedCallers, want) {
		t.Fatalf("AllowedCallers = %#v, want %#v", cfg.AllowedCallers, want)
	}
}

func TestLoadTemplateDailyLimit(t *testing.T) {
	clearConfigEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.TemplateDailyLimit != 1_000 {
		t.Fatalf("TemplateDailyLimit = %d, want 1000", cfg.TemplateDailyLimit)
	}

	t.Setenv("NOTIFICATION_TEMPLATE_DAILY_LIMIT", "250")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load(custom limit) error = %v", err)
	}
	if cfg.TemplateDailyLimit != 250 {
		t.Fatalf("TemplateDailyLimit = %d, want 250", cfg.TemplateDailyLimit)
	}
}

func TestLoadDatabasePoolDefaultsAndOverrides(t *testing.T) {
	clearConfigEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.DBMaxOpenConns != 5 {
		t.Fatalf("DBMaxOpenConns = %d, want 5", cfg.DBMaxOpenConns)
	}
	if cfg.DBMaxIdleConns != 2 {
		t.Fatalf("DBMaxIdleConns = %d, want 2", cfg.DBMaxIdleConns)
	}
	if cfg.DBConnMaxLifetime != 30*time.Minute {
		t.Fatalf("DBConnMaxLifetime = %s, want 30m", cfg.DBConnMaxLifetime)
	}

	t.Setenv("DB_MAX_OPEN_CONNS", "8")
	t.Setenv("DB_MAX_IDLE_CONNS", "3")
	t.Setenv("DB_CONN_MAX_LIFETIME", "45m")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load(overrides) error = %v", err)
	}
	if cfg.DBMaxOpenConns != 8 || cfg.DBMaxIdleConns != 3 || cfg.DBConnMaxLifetime != 45*time.Minute {
		t.Fatalf("database pool config = %d/%d/%s, want 8/3/45m",
			cfg.DBMaxOpenConns, cfg.DBMaxIdleConns, cfg.DBConnMaxLifetime)
	}
}

func TestLoadRejectsInvalidDatabasePool(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{name: "nonpositive open", env: map[string]string{"DB_MAX_OPEN_CONNS": "0"}, want: "DB_MAX_OPEN_CONNS"},
		{name: "nonpositive idle", env: map[string]string{"DB_MAX_IDLE_CONNS": "0"}, want: "DB_MAX_IDLE_CONNS"},
		{name: "idle exceeds open", env: map[string]string{
			"DB_MAX_OPEN_CONNS": "2",
			"DB_MAX_IDLE_CONNS": "3",
		}, want: "must not exceed"},
		{name: "nonpositive lifetime", env: map[string]string{
			"DB_CONN_MAX_LIFETIME": "0s",
		}, want: "DB_CONN_MAX_LIFETIME"},
		{name: "invalid lifetime", env: map[string]string{
			"DB_CONN_MAX_LIFETIME": "later",
		}, want: "DB_CONN_MAX_LIFETIME"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			clearConfigEnv(t)
			for key, value := range test.env {
				t.Setenv(key, value)
			}
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Load() error = %v, want containing %q", err, test.want)
			}
		})
	}
}

func TestLoadRejectsNonPositiveTemplateDailyLimit(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("NOTIFICATION_TEMPLATE_DAILY_LIMIT", "0")

	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want non-positive template daily limit rejected")
	}
}

func TestValidateModeRequirements(t *testing.T) {
	base := Config{
		WorkerEligibilityToken:     strings.Repeat("a", 64),
		Environment:                EnvironmentDevelopment,
		DatabaseURL:                "postgres://notification:password@localhost:5432/notification",
		AllowedCallers:             []string{"account-api"},
		DataEncryptionKey:          make([]byte, 32),
		HashKey:                    []byte("01234567890123456789012345678901"),
		QueueDriver:                "servicebus",
		ServiceBusConnectionString: "Endpoint=sb://localhost/;SharedAccessKeyName=local;SharedAccessKey=local",
		ServiceBusQueueName:        "notifications-email",
		SMTPAddr:                   "smtp.example.test:587",
		SMTPFrom:                   "noreply@alive.org.tw",
		VAPIDPublicKey:             "public-key",
		VAPIDPrivateKey:            "private-key",
		VAPIDSubject:               "mailto:support@alive.org.tw",
	}

	migrate := Config{
		Environment: EnvironmentDevelopment,
		DatabaseURL: base.DatabaseURL,
	}
	if err := migrate.Validate("migrate"); err != nil {
		t.Fatalf("Validate(migrate) error = %v", err)
	}

	api := base
	api.SMTPAddr = ""
	api.SMTPFrom = ""
	if err := api.Validate("api"); err != nil {
		t.Fatalf("Validate(api) error = %v", err)
	}

	worker := base
	worker.AllowedCallers = nil
	worker.HashKey = nil
	if err := worker.Validate("worker"); err != nil {
		t.Fatalf("Validate(worker) error = %v", err)
	}

	for _, test := range []struct {
		name string
		mode string
		edit func(*Config)
	}{
		{name: "all modes need database", mode: "migrate", edit: func(c *Config) { c.DatabaseURL = "" }},
		{name: "api needs encryption", mode: "api", edit: func(c *Config) { c.DataEncryptionKey = nil }},
		{name: "api needs hash", mode: "api", edit: func(c *Config) { c.HashKey = nil }},
		{name: "api needs callers", mode: "api", edit: func(c *Config) { c.AllowedCallers = nil }},
		{name: "api needs service bus", mode: "api", edit: func(c *Config) { c.QueueDriver = "memory" }},
		{name: "worker needs eligibility token", mode: "worker", edit: func(c *Config) { c.WorkerEligibilityToken = "" }},
		{name: "worker rejects malformed eligibility token", mode: "worker", edit: func(c *Config) { c.WorkerEligibilityToken = strings.Repeat("g", 64) }},
		{name: "worker needs encryption", mode: "worker", edit: func(c *Config) { c.DataEncryptionKey = nil }},
		{name: "worker needs service bus", mode: "worker", edit: func(c *Config) { c.QueueDriver = "memory" }},
		{name: "worker needs smtp", mode: "worker", edit: func(c *Config) { c.SMTPAddr = "" }},
		{name: "worker needs VAPID public key", mode: "worker", edit: func(c *Config) { c.VAPIDPublicKey = "" }},
		{name: "worker needs VAPID private key", mode: "worker", edit: func(c *Config) { c.VAPIDPrivateKey = "" }},
		{name: "worker needs VAPID subject", mode: "worker", edit: func(c *Config) { c.VAPIDSubject = "" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := base
			test.edit(&cfg)
			if err := cfg.Validate(test.mode); err == nil {
				t.Fatalf("Validate(%s) error = nil", test.mode)
			}
		})
	}
}

func TestValidateProductionRestrictionsApplyToEveryMode(t *testing.T) {
	for _, mode := range []string{"api", "worker", "migrate"} {
		t.Run(mode+"/dev-header", func(t *testing.T) {
			cfg := validProductionModeConfig(mode)
			cfg.AllowDevCallerHeader = true
			if err := cfg.Validate(mode); err == nil {
				t.Fatalf("Validate(%s) accepted development caller header", mode)
			}
		})
		t.Run(mode+"/connection-string", func(t *testing.T) {
			cfg := validProductionModeConfig(mode)
			cfg.ServiceBusConnectionString = "Endpoint=sb://localhost/;SharedAccessKeyName=local;SharedAccessKey=local"
			if err := cfg.Validate(mode); err == nil {
				t.Fatalf("Validate(%s) accepted Service Bus connection string", mode)
			}
		})
	}
}

func validProductionModeConfig(mode string) Config {
	cfg := Config{
		WorkerEligibilityToken: strings.Repeat("a", 64),
		Environment:            EnvironmentProduction,
		DatabaseURL:            "postgres://notification:password@localhost:5432/notification",
		DataEncryptionKey:      make([]byte, 32),
		QueueDriver:            "servicebus",
		ServiceBusNamespace:    "notification.servicebus.windows.net",
		ServiceBusQueueName:    "notifications-email",
		SMTPAddr:               "smtp.example.test:587",
		SMTPFrom:               "noreply@alive.org.tw",
		VAPIDPublicKey:         "public-key",
		VAPIDPrivateKey:        "private-key",
		VAPIDSubject:           "mailto:support@alive.org.tw",
	}
	if mode == "api" {
		cfg.AllowedCallers = []string{"account-api"}
		cfg.HashKey = []byte("01234567890123456789012345678901")
	}
	return cfg
}

func setProductionEnv(t *testing.T) {
	t.Helper()
	clearConfigEnv(t)
	t.Setenv("ENVIRONMENT", "production")
	t.Setenv("DATABASE_URL", "postgres://notification:password@localhost:5432/notification")
	t.Setenv("NOTIFICATION_ALLOWED_CALLERS", "account-api,hhc-web-api")
	t.Setenv("NOTIFICATION_DATA_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	t.Setenv("NOTIFICATION_HASH_KEY", "01234567890123456789012345678901")
	t.Setenv("QUEUE_DRIVER", "servicebus")
	t.Setenv("SERVICEBUS_NAMESPACE", "notification.servicebus.windows.net")
	t.Setenv("SMTP_ADDR", "smtp.example.test:587")
	t.Setenv("SMTP_FROM", "noreply@example.test")
	t.Setenv("VAPID_PUBLIC_KEY", "public-key")
	t.Setenv("VAPID_PRIVATE_KEY", "private-key")
	t.Setenv("VAPID_SUBJECT", "mailto:support@alive.org.tw")
}

func clearConfigEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"SES_FEEDBACK_DLQ_URL", "SES_FEEDBACK_QUEUE_URL", "SES_FEEDBACK_TOPIC_ARN", "EMAIL_PROVIDER", "SES_REGION", "SES_ROLE_ARN", "SES_ENTRA_TOKEN_SCOPE", "SES_CONFIGURATION_SET", "SES_FROM", "AZURE_CLIENT_ID",
		"NOTIFICATION_GRAPH_WORKER_ENABLED", "NOTIFICATION_GRAPH_REPLY_TO",
		"NOTIFICATION_REGISTRATION_MAIL_ENABLED", "NOTIFICATION_ANNUAL_FEES_ENABLED",
		"ENVIRONMENT", "PORT", "DATABASE_URL", "NOTIFICATION_WORKER_ELIGIBILITY_TOKEN", "NOTIFICATION_ALLOWED_CALLERS", "NOTIFICATION_ENGAGEMENT_STATUS_TOKEN", "NOTIFICATION_ACCOUNT_PRIVATE_TOKEN", "NOTIFICATION_ENGAGEMENT_SEND_TOKEN",
		"NOTIFICATION_ALLOW_DEV_CALLER_HEADER", "NOTIFICATION_DATA_ENCRYPTION_KEY", "NOTIFICATION_HASH_KEY",
		"NOTIFICATION_ACTIVE_ENCRYPTION_KEY_ID", "NOTIFICATION_ENCRYPTION_KEYS_JSON",
		"NOTIFICATION_ACTIVE_HASH_KEY_ID", "NOTIFICATION_HASH_KEYS_JSON",
		"QUEUE_DRIVER", "SERVICEBUS_NAMESPACE", "SERVICEBUS_QUEUE_NAME", "SERVICEBUS_CONNECTION_STRING",
		"SMTP_ADDR", "SMTP_USERNAME", "SMTP_PASSWORD", "SMTP_FROM", "NOTIFICATIONS_DISABLED",
		"VAPID_PUBLIC_KEY", "VAPID_PRIVATE_KEY", "VAPID_SUBJECT",
		"NOTIFICATION_TEMPLATE_DAILY_LIMIT", "SHUTDOWN_TIMEOUT_SECONDS",
		"DB_MAX_OPEN_CONNS", "DB_MAX_IDLE_CONNS", "DB_CONN_MAX_LIFETIME",
	} {
		t.Setenv(key, "")
	}
}

func TestSMTPBudgetConfigurationValidation(t *testing.T) {
	t.Setenv("SMTP_EMAILS_PER_HOUR", "0")
	if _, err := Load(); err == nil {
		t.Fatal("zero SMTP quota accepted")
	}
	t.Setenv("SMTP_EMAILS_PER_HOUR", "100")
	t.Setenv("SMTP_TRANSACTIONAL_RESERVE_PER_HOUR", "100")
	if _, err := Load(); err == nil {
		t.Fatal("reserve consuming the whole quota accepted")
	}
}

func TestSESWorkerConfigDoesNotRequireSMTP(t *testing.T) {
	clearConfigEnv(t)
	for key, value := range map[string]string{
		"DATABASE_URL": "postgres://localhost/notification_test", "NOTIFICATION_DATA_ENCRYPTION_KEY": base64.StdEncoding.EncodeToString(make([]byte, 32)),
		"SERVICEBUS_NAMESPACE": "test.servicebus.windows.net", "VAPID_PUBLIC_KEY": "public", "VAPID_PRIVATE_KEY": "private", "VAPID_SUBJECT": "mailto:test@example.test",
		"NOTIFICATION_WORKER_ELIGIBILITY_TOKEN": strings.Repeat("a", 64),
		"EMAIL_PROVIDER":                        "ses", "SES_REGION": "ap-northeast-1", "SES_ROLE_ARN": "arn:aws:iam::123456789012:role/sender", "AZURE_CLIENT_ID": "11111111-1111-1111-1111-111111111111",
		"SES_ENTRA_TOKEN_SCOPE": "api://test/.default", "SES_CONFIGURATION_SET": "events", "SES_FROM": "sender@example.test",
	} {
		t.Setenv(key, value)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate("worker"); err != nil {
		t.Fatalf("SES incorrectly requires SMTP: %v", err)
	}
	cfg.SES.TokenScope = ""
	if err := cfg.Validate("worker"); err == nil {
		t.Fatal("missing federation scope accepted")
	}
	cfg.EmailProvider = "unrecognized"
	if err := cfg.Validate("worker"); err == nil {
		t.Fatal("unknown provider accepted")
	}
}

func TestEngagementStatusListenerConfiguration(t *testing.T) {
	setProductionEnv(t)
	cfg, err := Load()
	if err != nil || cfg.EngagementStatusToken != "" {
		t.Fatal("status listener must default to disabled")
	}
	token := strings.Repeat("a", 64)
	t.Setenv("NOTIFICATION_ENGAGEMENT_STATUS_TOKEN", token)
	cfg, err = Load()
	if err != nil || cfg.EngagementStatusToken != token {
		t.Fatal("status credential was not loaded")
	}
	if err := cfg.Validate("api"); err == nil {
		t.Fatal("status listener accepted a disabled Engagement caller")
	}
	cfg.AllowedCallers = append(cfg.AllowedCallers, "engagement-api")
	if err := cfg.Validate("api"); err != nil {
		t.Fatal(err)
	}
	cfg.Port = "8082"
	if err := cfg.Validate("api"); err == nil {
		t.Fatal("status listener overlaps the Dapr listener")
	}
	cfg.Port = "8081"
	for _, invalid := range []string{token[:63], token + " ", strings.Repeat("g", 64)} {
		cfg.EngagementStatusToken = invalid
		if err := cfg.Validate("api"); err == nil {
			t.Fatal("malformed status credential accepted")
		}
	}
}

func TestPrivateAPICredentialsAreOptionalAndDistinct(t *testing.T) {
	setProductionEnv(t)
	t.Setenv("NOTIFICATION_ALLOWED_CALLERS", "account-api,engagement-api")
	account := strings.Repeat("a", 64)
	send := strings.Repeat("b", 64)
	status := strings.Repeat("c", 64)
	t.Setenv("NOTIFICATION_OPERATIONS_SEND_TOKEN", strings.Repeat("d", 64))
	t.Setenv("NOTIFICATION_ACCOUNT_PRIVATE_TOKEN", account)
	t.Setenv("NOTIFICATION_ENGAGEMENT_SEND_TOKEN", send)
	t.Setenv("NOTIFICATION_ENGAGEMENT_STATUS_TOKEN", status)
	cfg, err := Load()
	if err != nil || cfg.AccountPrivateToken != account || cfg.EngagementSendToken != send || cfg.OperationsSendToken != strings.Repeat("d", 64) {
		t.Fatal("private write credentials did not load")
	}
	if err := cfg.Validate("api"); err != nil {
		t.Fatal(err)
	}
	for _, edit := range []func(*Config){
		func(c *Config) { c.OperationsSendToken = account },
		func(c *Config) { c.OperationsSendToken = "invalid" },
		func(c *Config) { c.AccountPrivateToken = strings.ToUpper(send) },
		func(c *Config) { c.AccountPrivateToken = status },
		func(c *Config) { c.EngagementSendToken = status },
		func(c *Config) { c.EngagementSendToken = send + " " },
		func(c *Config) { c.AllowedCallers = []string{"engagement-api"} },
		func(c *Config) { c.AllowedCallers = []string{"account-api"} },
		func(c *Config) { c.Port = "8082" },
	} {
		invalid := cfg
		edit(&invalid)
		if err := invalid.Validate("api"); err == nil {
			t.Fatal("invalid private API credentials, caller scope or port accepted")
		}
	}
}

func TestRegistrationMailRequiresOptIn(t *testing.T) {
	clearConfigEnv(t)
	for _, v := range []string{"", "false", "true", "enabled"} {
		t.Setenv("NOTIFICATION_REGISTRATION_MAIL_ENABLED", v)
		c, err := Load()
		if (err != nil) != (v == "enabled") || c.RegistrationMailEnabled != (v == "true") || c.AnnualFeesEnabled {
			t.Fatal("registration admission flag")
		}
	}
}

func TestAnnualFeesRequireIndependentOptIn(t *testing.T) {
	clearConfigEnv(t)
	for _, v := range []string{"", "false", "true", "enabled"} {
		t.Setenv("NOTIFICATION_ANNUAL_FEES_ENABLED", v)
		c, err := Load()
		if (err != nil) != (v == "enabled") || c.AnnualFeesEnabled != (v == "true") || c.RegistrationMailEnabled {
			t.Fatal("annual fee admission flag")
		}
	}
}

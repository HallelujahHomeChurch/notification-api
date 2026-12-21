package config

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/HallelujahHomeChurch/notification-api/internal/providers"
	"github.com/HallelujahHomeChurch/notification-api/internal/sesfeedback"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/google/uuid"
)

const (
	EngagementStatusPort     = 8082
	EnvironmentDevelopment   = "development"
	EnvironmentProduction    = "production"
	legacyKeyID              = "legacy-v1"
	defaultDBMaxOpenConns    = 5
	defaultDBMaxIdleConns    = 2
	defaultDBConnMaxLifetime = 30 * time.Minute
)

type Config struct {
	BookingTestPortal          bool
	RegistrationMailEnabled    bool
	AnnualFeesEnabled          bool
	SESFeedbackQueueURL        string
	SESFeedbackTopicARN        string
	SESFeedbackDLQURL          string
	EmailProvider              string
	GraphWorkerEnabled         bool
	Graph                      providers.GraphConfig
	GraphDailyBudget           int
	GraphDailyReserve          int
	SES                        providers.SESConfig
	Environment                string
	Port                       string
	DatabaseURL                string
	DBMaxOpenConns             int
	DBMaxIdleConns             int
	DBConnMaxLifetime          time.Duration
	AllowedCallers             []string
	EngagementStatusToken      string
	AccountPrivateToken        string
	EngagementSendToken        string
	OperationsSendToken        string
	WorkerEligibilityToken     string
	AllowDevCallerHeader       bool
	ActiveEncryptionKeyID      string
	EncryptionKeys             map[string][]byte
	DataEncryptionKey          []byte
	ActiveHashKeyID            string
	HashKeys                   map[string][]byte
	HashKey                    []byte
	QueueDriver                string
	ServiceBusNamespace        string
	ServiceBusQueueName        string
	ServiceBusConnectionString string
	SMTPEmailsPerMinute        int
	SMTPEmailsPerHour          int
	SMTPReservePerMinute       int
	SMTPReservePerHour         int
	SMTPAddr                   string
	SMTPUsername               string
	SMTPPassword               string
	SMTPFrom                   string
	SMTPFromName               string
	VAPIDPublicKey             string
	VAPIDPrivateKey            string
	VAPIDSubject               string
	NotificationsDisabled      bool
	EmailPaused                bool
	ExposeDeliveryEvidence     bool
	TemplateDailyLimit         int
	ShutdownTimeout            time.Duration
}

func Load() (Config, error) {
	registrationMailEnabled, err := boolEnv("NOTIFICATION_REGISTRATION_MAIL_ENABLED", false)
	if err != nil {
		return Config{}, err
	}
	annualFeesEnabled, err := boolEnv("NOTIFICATION_ANNUAL_FEES_ENABLED", false)
	if err != nil {
		return Config{}, err
	}
	bookingTestPortal, err := boolEnv("NOTIFICATION_BOOKING_TEST_PORTAL", false)
	if err != nil {
		return Config{}, err
	}
	allowDevCallerHeader, err := boolEnv("NOTIFICATION_ALLOW_DEV_CALLER_HEADER", false)
	if err != nil {
		return Config{}, err
	}
	notificationsDisabled, err := boolEnv("NOTIFICATIONS_DISABLED", false)
	if err != nil {
		return Config{}, err
	}
	emailPaused, err := boolEnv("NOTIFICATION_EMAIL_PAUSED", false)
	if err != nil {
		return Config{}, err
	}
	exposeDeliveryEvidence, err := boolEnv("NOTIFICATION_STATUS_DELIVERY_EVIDENCE", false)
	if err != nil {
		return Config{}, err
	}
	templateDailyLimit, err := intEnv("NOTIFICATION_TEMPLATE_DAILY_LIMIT", 1_000)
	if err != nil {
		return Config{}, err
	}
	if templateDailyLimit <= 0 {
		return Config{}, fmt.Errorf("NOTIFICATION_TEMPLATE_DAILY_LIMIT must be positive")
	}
	shutdownTimeoutSeconds, err := intEnv("SHUTDOWN_TIMEOUT_SECONDS", 30)
	if err != nil {
		return Config{}, err
	}
	if shutdownTimeoutSeconds <= 0 {
		return Config{}, fmt.Errorf("SHUTDOWN_TIMEOUT_SECONDS must be positive")
	}
	smtpMinute, err := intEnv("SMTP_EMAILS_PER_MINUTE", 20)
	if err != nil {
		return Config{}, err
	}
	smtpHour, err := intEnv("SMTP_EMAILS_PER_HOUR", 100)
	if err != nil {
		return Config{}, err
	}
	smtpReserveMinute, err := intEnv("SMTP_TRANSACTIONAL_RESERVE_PER_MINUTE", 5)
	if err != nil {
		return Config{}, err
	}
	smtpReserveHour, err := intEnv("SMTP_TRANSACTIONAL_RESERVE_PER_HOUR", 20)
	if err != nil {
		return Config{}, err
	}
	if smtpMinute <= 0 || smtpHour <= 0 || smtpReserveMinute < 0 || smtpReserveHour < 0 || smtpReserveMinute >= smtpMinute || smtpReserveHour >= smtpHour {
		return Config{}, fmt.Errorf("SMTP quotas must be positive and reserves smaller than quotas")
	}
	dbMaxOpenConns, err := intEnv("DB_MAX_OPEN_CONNS", defaultDBMaxOpenConns)
	if err != nil {
		return Config{}, err
	}
	if dbMaxOpenConns <= 0 {
		return Config{}, fmt.Errorf("DB_MAX_OPEN_CONNS must be positive")
	}
	dbMaxIdleConns, err := intEnv("DB_MAX_IDLE_CONNS", defaultDBMaxIdleConns)
	if err != nil {
		return Config{}, err
	}
	if dbMaxIdleConns <= 0 {
		return Config{}, fmt.Errorf("DB_MAX_IDLE_CONNS must be positive")
	}
	if dbMaxIdleConns > dbMaxOpenConns {
		return Config{}, fmt.Errorf("DB_MAX_IDLE_CONNS must not exceed DB_MAX_OPEN_CONNS")
	}
	dbConnMaxLifetime, err := durationEnv("DB_CONN_MAX_LIFETIME", defaultDBConnMaxLifetime)
	if err != nil {
		return Config{}, err
	}
	if dbConnMaxLifetime <= 0 {
		return Config{}, fmt.Errorf("DB_CONN_MAX_LIFETIME must be positive")
	}

	graphWorkerEnabled, err := boolEnv("NOTIFICATION_GRAPH_WORKER_ENABLED", false)
	if err != nil {
		return Config{}, err
	}
	graph := providers.GraphConfig{SenderUserID: os.Getenv("NOTIFICATION_GRAPH_SENDER_MAILBOX_ID")}
	var graphDailyBudget, graphDailyReserve int
	if graphWorkerEnabled {
		graph.ManagedIdentityClientID = os.Getenv("NOTIFICATION_GRAPH_WORKER_CLIENT_ID")
		graph.From = os.Getenv("NOTIFICATION_GRAPH_FROM")
		graph.FromName = os.Getenv("NOTIFICATION_GRAPH_FROM_NAME")
		graph.ReplyTo = os.Getenv("NOTIFICATION_GRAPH_REPLY_TO")
		graphDailyBudget, err = intEnv("NOTIFICATION_GRAPH_DAILY_BUDGET", 0)
		if err != nil {
			return Config{}, err
		}
		graphDailyReserve, err = intEnv("NOTIFICATION_GRAPH_DAILY_RESERVE", 0)
		if err != nil {
			return Config{}, err
		}
	}

	activeEncryptionKeyID, encryptionKeys, dataEncryptionKey, err := loadEncryptionKeys()
	if err != nil {
		return Config{}, err
	}
	activeHashKeyID, hashKeys, hashKey, err := loadHashKeys()
	if err != nil {
		return Config{}, err
	}
	cfg := Config{
		EmailProvider:              env("EMAIL_PROVIDER", "smtp"),
		BookingTestPortal:          bookingTestPortal,
		RegistrationMailEnabled:    registrationMailEnabled,
		AnnualFeesEnabled:          annualFeesEnabled,
		GraphWorkerEnabled:         graphWorkerEnabled,
		Graph:                      graph,
		GraphDailyBudget:           graphDailyBudget,
		GraphDailyReserve:          graphDailyReserve,
		SESFeedbackDLQURL:          os.Getenv("SES_FEEDBACK_DLQ_URL"),
		SESFeedbackQueueURL:        os.Getenv("SES_FEEDBACK_QUEUE_URL"),
		SESFeedbackTopicARN:        os.Getenv("SES_FEEDBACK_TOPIC_ARN"),
		SES:                        providers.SESConfig{Region: os.Getenv("SES_REGION"), RoleARN: os.Getenv("SES_ROLE_ARN"), ManagedIdentityClientID: os.Getenv("AZURE_CLIENT_ID"), TokenScope: os.Getenv("SES_ENTRA_TOKEN_SCOPE"), From: os.Getenv("SES_FROM"), FromName: env("SMTP_FROM_NAME", "哈利路亞家教會"), ConfigurationSet: os.Getenv("SES_CONFIGURATION_SET")},
		Environment:                env("ENVIRONMENT", EnvironmentDevelopment),
		Port:                       env("PORT", "8081"),
		DatabaseURL:                os.Getenv("DATABASE_URL"),
		DBMaxOpenConns:             dbMaxOpenConns,
		DBMaxIdleConns:             dbMaxIdleConns,
		DBConnMaxLifetime:          dbConnMaxLifetime,
		AllowedCallers:             parseCallers(os.Getenv("NOTIFICATION_ALLOWED_CALLERS")),
		AllowDevCallerHeader:       allowDevCallerHeader,
		EngagementStatusToken:      os.Getenv("NOTIFICATION_ENGAGEMENT_STATUS_TOKEN"),
		AccountPrivateToken:        os.Getenv("NOTIFICATION_ACCOUNT_PRIVATE_TOKEN"),
		OperationsSendToken:        os.Getenv("NOTIFICATION_OPERATIONS_SEND_TOKEN"),
		EngagementSendToken:        os.Getenv("NOTIFICATION_ENGAGEMENT_SEND_TOKEN"),
		WorkerEligibilityToken:     os.Getenv("NOTIFICATION_WORKER_ELIGIBILITY_TOKEN"),
		ActiveEncryptionKeyID:      activeEncryptionKeyID,
		EncryptionKeys:             encryptionKeys,
		DataEncryptionKey:          dataEncryptionKey,
		ActiveHashKeyID:            activeHashKeyID,
		HashKeys:                   hashKeys,
		HashKey:                    hashKey,
		QueueDriver:                env("QUEUE_DRIVER", "servicebus"),
		ServiceBusNamespace:        os.Getenv("SERVICEBUS_NAMESPACE"),
		ServiceBusQueueName:        env("SERVICEBUS_QUEUE_NAME", "notifications-email"),
		ServiceBusConnectionString: os.Getenv("SERVICEBUS_CONNECTION_STRING"),
		SMTPEmailsPerMinute:        smtpMinute, SMTPEmailsPerHour: smtpHour, SMTPReservePerMinute: smtpReserveMinute, SMTPReservePerHour: smtpReserveHour,
		SMTPAddr:               os.Getenv("SMTP_ADDR"),
		SMTPUsername:           os.Getenv("SMTP_USERNAME"),
		SMTPPassword:           os.Getenv("SMTP_PASSWORD"),
		SMTPFrom:               os.Getenv("SMTP_FROM"),
		SMTPFromName:           env("SMTP_FROM_NAME", "哈利路亞家教會"),
		VAPIDPublicKey:         os.Getenv("VAPID_PUBLIC_KEY"),
		VAPIDPrivateKey:        os.Getenv("VAPID_PRIVATE_KEY"),
		VAPIDSubject:           os.Getenv("VAPID_SUBJECT"),
		NotificationsDisabled:  notificationsDisabled,
		EmailPaused:            emailPaused,
		ExposeDeliveryEvidence: exposeDeliveryEvidence,
		TemplateDailyLimit:     templateDailyLimit,
		ShutdownTimeout:        time.Duration(shutdownTimeoutSeconds) * time.Second,
	}

	if err := cfg.validateLoaded(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c Config) validateLoaded() error {
	switch c.EmailProvider {
	case "", "smtp", "ses", "graph", "graph-transactional":
	default:
		return fmt.Errorf("EMAIL_PROVIDER must be smtp, ses, graph or graph-transactional")
	}
	if c.Environment != EnvironmentDevelopment && c.Environment != EnvironmentProduction {
		return fmt.Errorf("ENVIRONMENT must be development or production")
	}
	return nil
}

func (c Config) Validate(mode string) error {
	if err := c.validateLoaded(); err != nil {
		return err
	}
	if c.Environment == EnvironmentProduction {
		if c.ServiceBusConnectionString != "" {
			return fmt.Errorf("SERVICEBUS_CONNECTION_STRING is development-only")
		}
		if c.AllowDevCallerHeader {
			return fmt.Errorf("NOTIFICATION_ALLOW_DEV_CALLER_HEADER must be false in production")
		}
	}
	if c.DatabaseURL == "" {
		return fmt.Errorf("DATABASE_URL is required")
	}
	switch mode {
	case "migrate":
		return nil
	case "api":
		if c.GraphWorkerEnabled {
			return fmt.Errorf("NOTIFICATION_GRAPH_WORKER_ENABLED is worker-only")
		}
		if c.EmailProvider == "graph" || c.EmailProvider == "graph-transactional" {
			id, err := uuid.Parse(c.Graph.SenderUserID)
			if err != nil || id == uuid.Nil || id.String() != c.Graph.SenderUserID {
				return fmt.Errorf("NOTIFICATION_GRAPH_SENDER_MAILBOX_ID must be a canonical nonzero UUID")
			}
		}
		if err := c.validateEncryptionAndServiceBus(); err != nil {
			return err
		}
		if len(c.HashKey) < 32 {
			return fmt.Errorf("NOTIFICATION_HASH_KEY must contain at least 32 bytes")
		}
		seenCredentials := make(map[string]bool, 4)
		for _, scope := range []struct{ name, token, caller string }{
			{"NOTIFICATION_ENGAGEMENT_STATUS_TOKEN", c.EngagementStatusToken, "engagement-api"},
			{"NOTIFICATION_ACCOUNT_PRIVATE_TOKEN", c.AccountPrivateToken, "account-api"},
			{"NOTIFICATION_ENGAGEMENT_SEND_TOKEN", c.EngagementSendToken, "engagement-api"},
			{"NOTIFICATION_OPERATIONS_SEND_TOKEN", c.OperationsSendToken, "operations-api"},
		} {
			if scope.token == "" {
				continue
			}
			key, err := hex.DecodeString(scope.token)
			if err != nil || len(key) != 32 {
				return fmt.Errorf("%s must encode 32 bytes as hex", scope.name)
			}
			if seenCredentials[string(key)] {
				return fmt.Errorf("private notification API credentials must be distinct")
			}
			seenCredentials[string(key)] = true
			if scope.caller != "operations-api" && !slices.Contains(c.AllowedCallers, scope.caller) {
				return fmt.Errorf("%s requires %s in NOTIFICATION_ALLOWED_CALLERS", scope.name, scope.caller)
			}
		}
		if len(seenCredentials) != 0 {
			port, err := strconv.Atoi(c.Port)
			if err != nil || port < 1 || port > 65535 || port == EngagementStatusPort {
				return fmt.Errorf("private notification API requires a valid PORT distinct from %d", EngagementStatusPort)
			}
		}
		if len(c.AllowedCallers) == 0 {
			return fmt.Errorf("NOTIFICATION_ALLOWED_CALLERS is required")
		}
		return nil
	case "worker":
		key, err := hex.DecodeString(c.WorkerEligibilityToken)
		if err != nil || len(key) != 32 {
			return fmt.Errorf("NOTIFICATION_WORKER_ELIGIBILITY_TOKEN must encode 32 bytes as hex")
		}
		if err := c.validateEncryptionAndServiceBus(); err != nil {
			return err
		}
		switch c.EmailProvider {
		case "", "smtp":
			if c.SMTPAddr == "" || c.SMTPFrom == "" {
				return fmt.Errorf("SMTP_ADDR and SMTP_FROM are required")
			}
		case "ses":
			if err := providers.ValidateSESConfig(c.SES); err != nil {
				return err
			}
		case "graph":
			if !c.GraphWorkerEnabled {
				return fmt.Errorf("EMAIL_PROVIDER=graph requires NOTIFICATION_GRAPH_WORKER_ENABLED=true")
			}
		default:
			return fmt.Errorf("worker EMAIL_PROVIDER must be smtp, ses, or graph")
		}
		if c.GraphWorkerEnabled {
			if err := providers.ValidateGraphConfig(c.Graph); err != nil {
				return err
			}
			if c.GraphDailyBudget <= 0 || c.GraphDailyReserve < 0 || c.GraphDailyReserve >= c.GraphDailyBudget {
				return fmt.Errorf("Graph daily budget must be positive and its reserve smaller than the budget")
			}
		}
		if c.SESFeedbackQueueURL != "" || c.SESFeedbackTopicARN != "" || c.SESFeedbackDLQURL != "" {
			if err := providers.ValidateSESConfig(c.SES); err != nil {
				return err
			}
			feedback, err := c.FeedbackConfig()
			if err != nil {
				return err
			}
			if err := feedback.Validate(); err != nil {
				return err
			}
		}
		if c.VAPIDPublicKey == "" || c.VAPIDPrivateKey == "" || c.VAPIDSubject == "" {
			return fmt.Errorf("VAPID_PUBLIC_KEY, VAPID_PRIVATE_KEY, and VAPID_SUBJECT are required")
		}
		return nil
	default:
		return fmt.Errorf("mode must be api, worker, or migrate")
	}
}

func (c Config) validateEncryptionAndServiceBus() error {
	if len(c.DataEncryptionKey) != 32 {
		return fmt.Errorf("NOTIFICATION_DATA_ENCRYPTION_KEY must decode to 32 bytes")
	}
	if c.QueueDriver != "servicebus" {
		return fmt.Errorf("QUEUE_DRIVER must be servicebus")
	}
	if c.ServiceBusNamespace == "" && c.ServiceBusConnectionString == "" {
		return fmt.Errorf("SERVICEBUS_NAMESPACE or SERVICEBUS_CONNECTION_STRING is required")
	}
	return nil
}

func parseCallers(value string) []string {
	seen := make(map[string]struct{})
	var callers []string
	for _, caller := range strings.Split(value, ",") {
		caller = strings.TrimSpace(caller)
		if caller == "" {
			continue
		}
		if _, ok := seen[caller]; ok {
			continue
		}
		seen[caller] = struct{}{}
		callers = append(callers, caller)
	}
	return callers
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func boolEnv(key string, fallback bool) (bool, error) {
	value := os.Getenv(key)
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("%s must be boolean: %w", key, err)
	}
	return parsed, nil
}

func intEnv(key string, fallback int) (int, error) {
	value := os.Getenv(key)
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer: %w", key, err)
	}
	return parsed, nil
}

func durationEnv(key string, fallback time.Duration) (time.Duration, error) {
	value := os.Getenv(key)
	if value == "" {
		return fallback, nil
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("%s must be a duration: %w", key, err)
	}
	return parsed, nil
}

func loadEncryptionKeys() (string, map[string][]byte, []byte, error) {
	activeID := os.Getenv("NOTIFICATION_ACTIVE_ENCRYPTION_KEY_ID")
	raw := os.Getenv("NOTIFICATION_ENCRYPTION_KEYS_JSON")
	if activeID == "" && raw == "" {
		value := os.Getenv("NOTIFICATION_DATA_ENCRYPTION_KEY")
		if value == "" {
			return "", nil, nil, nil
		}
		key, err := base64.StdEncoding.DecodeString(value)
		if err != nil {
			return "", nil, nil, fmt.Errorf("NOTIFICATION_DATA_ENCRYPTION_KEY must be base64: %w", err)
		}
		if len(key) != 32 {
			return "", nil, nil, fmt.Errorf("NOTIFICATION_DATA_ENCRYPTION_KEY must decode to 32 bytes")
		}
		return legacyKeyID, map[string][]byte{legacyKeyID: key}, key, nil
	}
	if activeID == "" || raw == "" {
		return "", nil, nil, fmt.Errorf(
			"NOTIFICATION_ACTIVE_ENCRYPTION_KEY_ID and NOTIFICATION_ENCRYPTION_KEYS_JSON must be set together",
		)
	}
	values, err := parseJSONKeyMap("NOTIFICATION_ENCRYPTION_KEYS_JSON", raw)
	if err != nil {
		return "", nil, nil, err
	}
	keys := make(map[string][]byte, len(values))
	for id, value := range values {
		key, err := base64.StdEncoding.DecodeString(value)
		if err != nil {
			return "", nil, nil, fmt.Errorf("NOTIFICATION_ENCRYPTION_KEYS_JSON key %q must be base64: %w", id, err)
		}
		if len(key) != 32 {
			return "", nil, nil, fmt.Errorf("NOTIFICATION_ENCRYPTION_KEYS_JSON key %q must decode to 32 bytes", id)
		}
		keys[id] = key
	}
	key, ok := keys[activeID]
	if !ok {
		return "", nil, nil, fmt.Errorf("NOTIFICATION_ACTIVE_ENCRYPTION_KEY_ID active key %q is missing", activeID)
	}
	if legacy := os.Getenv("NOTIFICATION_DATA_ENCRYPTION_KEY"); legacy != "" {
		legacyKey, err := base64.StdEncoding.DecodeString(legacy)
		if err != nil {
			return "", nil, nil, fmt.Errorf("NOTIFICATION_DATA_ENCRYPTION_KEY must be base64: %w", err)
		}
		if !bytes.Equal(legacyKey, keys[legacyKeyID]) {
			return "", nil, nil, fmt.Errorf("NOTIFICATION_DATA_ENCRYPTION_KEY must match NOTIFICATION_ENCRYPTION_KEYS_JSON key %q", legacyKeyID)
		}
	}
	return activeID, keys, key, nil
}

func loadHashKeys() (string, map[string][]byte, []byte, error) {
	activeID := os.Getenv("NOTIFICATION_ACTIVE_HASH_KEY_ID")
	raw := os.Getenv("NOTIFICATION_HASH_KEYS_JSON")
	if activeID == "" && raw == "" {
		value := os.Getenv("NOTIFICATION_HASH_KEY")
		if value == "" {
			return "", nil, nil, nil
		}
		key := []byte(value)
		if len(key) < 32 {
			return "", nil, nil, fmt.Errorf("NOTIFICATION_HASH_KEY must contain at least 32 bytes")
		}
		return legacyKeyID, map[string][]byte{legacyKeyID: key}, key, nil
	}
	if activeID == "" || raw == "" {
		return "", nil, nil, fmt.Errorf(
			"NOTIFICATION_ACTIVE_HASH_KEY_ID and NOTIFICATION_HASH_KEYS_JSON must be set together",
		)
	}
	values, err := parseJSONKeyMap("NOTIFICATION_HASH_KEYS_JSON", raw)
	if err != nil {
		return "", nil, nil, err
	}
	keys := make(map[string][]byte, len(values))
	for id, value := range values {
		key := []byte(value)
		if len(key) < 32 {
			return "", nil, nil, fmt.Errorf("NOTIFICATION_HASH_KEYS_JSON key %q must contain at least 32 bytes", id)
		}
		keys[id] = key
	}
	key, ok := keys[activeID]
	if !ok {
		return "", nil, nil, fmt.Errorf("NOTIFICATION_ACTIVE_HASH_KEY_ID active key %q is missing", activeID)
	}
	if legacy := os.Getenv("NOTIFICATION_HASH_KEY"); legacy != "" &&
		!bytes.Equal([]byte(legacy), keys[legacyKeyID]) {
		return "", nil, nil, fmt.Errorf("NOTIFICATION_HASH_KEY must match NOTIFICATION_HASH_KEYS_JSON key %q", legacyKeyID)
	}
	return activeID, keys, key, nil
}

func parseJSONKeyMap(name, raw string) (map[string]string, error) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	token, err := decoder.Token()
	if err != nil {
		return nil, fmt.Errorf("%s must be a JSON object: %w", name, err)
	}
	if delimiter, ok := token.(json.Delim); !ok || delimiter != '{' {
		return nil, fmt.Errorf("%s must be a JSON object", name)
	}

	values := make(map[string]string)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, fmt.Errorf("%s contains an invalid key ID: %w", name, err)
		}
		id, ok := token.(string)
		if !ok || strings.TrimSpace(id) == "" {
			return nil, fmt.Errorf("%s contains an empty key ID", name)
		}
		if _, exists := values[id]; exists {
			return nil, fmt.Errorf("%s contains duplicate key ID %q", name, id)
		}
		var value string
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("%s key %q must contain a string: %w", name, id, err)
		}
		values[id] = value
	}
	if _, err := decoder.Token(); err != nil {
		return nil, fmt.Errorf("%s must be a JSON object: %w", name, err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("%s must contain one JSON object", name)
		}
		return nil, fmt.Errorf("%s must contain one JSON object: %w", name, err)
	}
	return values, nil
}

func (c Config) FeedbackConfig() (sesfeedback.Config, error) {
	role, err := arn.Parse(c.SES.RoleARN)
	if err != nil {
		return sesfeedback.Config{}, err
	}
	return sesfeedback.Config{QueueURL: c.SESFeedbackQueueURL, DLQURL: c.SESFeedbackDLQURL, TopicARN: c.SESFeedbackTopicARN, AccountID: role.AccountID, Region: c.SES.Region, Sender: c.SES.From, ConfigurationSet: c.SES.ConfigurationSet}, nil
}

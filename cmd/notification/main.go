package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/HallelujahHomeChurch/notification-api/internal/accountcleanup"
	"github.com/HallelujahHomeChurch/notification-api/internal/config"
	"github.com/HallelujahHomeChurch/notification-api/internal/database"
	"github.com/HallelujahHomeChurch/notification-api/internal/dbphase"
	"github.com/HallelujahHomeChurch/notification-api/internal/dependencyhealth"
	"github.com/HallelujahHomeChurch/notification-api/internal/eligibilityclient"
	"github.com/HallelujahHomeChurch/notification-api/internal/httpapi"
	"github.com/HallelujahHomeChurch/notification-api/internal/jobidentity"
	"github.com/HallelujahHomeChurch/notification-api/internal/logging"
	"github.com/HallelujahHomeChurch/notification-api/internal/migrations"
	"github.com/HallelujahHomeChurch/notification-api/internal/outbox"
	"github.com/HallelujahHomeChurch/notification-api/internal/providers"
	"github.com/HallelujahHomeChurch/notification-api/internal/queue"
	"github.com/HallelujahHomeChurch/notification-api/internal/retention"
	"github.com/HallelujahHomeChurch/notification-api/internal/service"
	"github.com/HallelujahHomeChurch/notification-api/internal/sesfeedback"
	"github.com/HallelujahHomeChurch/notification-api/internal/store"
	"github.com/HallelujahHomeChurch/notification-api/internal/telemetry"
	"github.com/HallelujahHomeChurch/notification-api/internal/worker"
)

const startupTimeout = 10 * time.Second

type process func(context.Context) error
type closeFunc func(context.Context) error

type apiComponents struct {
	private   process
	monitor   process
	http      process
	outbox    process
	retention process
	close     closeFunc
}

type workerComponents struct {
	monitor  process
	feedback process
	http     process
	consumer process
	close    closeFunc
}

type app struct {
	loadConfig  func() (config.Config, error)
	buildAPI    func(context.Context, config.Config) (apiComponents, error)
	buildWorker func(context.Context, config.Config) (workerComponents, error)
	migrate     func(context.Context, config.Config) error
}

func main() {
	if err := logging.Init(); err != nil {
		slog.Error("invalid logging configuration", "error", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	application := productionApp()
	if err := application.run(ctx, os.Args[1:]); err != nil {
		slog.Error("notification-api stopped", "error", err)
		os.Exit(1)
	}
}

func productionApp() app {
	return app{
		loadConfig:  config.Load,
		buildAPI:    buildAPI,
		buildWorker: buildWorker,
		migrate:     runMigrations,
	}
}

func (a app) run(ctx context.Context, args []string) error {
	if len(args) != 1 || (args[0] != "api" && args[0] != "worker" && args[0] != "migrate") {
		return errors.New("usage: notification-api api|worker|migrate")
	}
	cfg, err := a.loadConfig()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	if err := cfg.Validate(args[0]); err != nil {
		return fmt.Errorf("validate %s config: %w", args[0], err)
	}
	if args[0] != "migrate" {
		name := "notification-api"
		if args[0] == "worker" {
			name = "notification-worker"
		}
		shutdownTelemetry := telemetry.Init(ctx, name)
		defer shutdownTelemetry()
	}

	switch args[0] {
	case "api":
		components, err := a.buildAPI(ctx, cfg)
		if err != nil {
			return err
		}
		processes := []process{components.http, components.outbox, components.retention}
		if components.private != nil {
			processes = append(processes, components.private)
		}
		if components.monitor != nil {
			processes = append(processes, components.monitor)
		}
		return runProcesses(ctx, cfg.ShutdownTimeout, components.close, processes...)
	case "worker":
		components, err := a.buildWorker(ctx, cfg)
		if err != nil {
			return err
		}
		processes := []process{components.http, components.consumer}
		if components.monitor != nil {
			processes = append(processes, components.monitor)
		}
		if components.feedback != nil {
			processes = append(processes, components.feedback)
		}
		return runProcesses(ctx, cfg.ShutdownTimeout, components.close, processes...)
	default:
		migrationCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		started := time.Now()
		slog.Info("notification_migrations_started")
		err := a.migrate(migrationCtx, cfg)
		slog.Info("notification_migrations_finished", "success", err == nil, "duration_ms", time.Since(started).Milliseconds())
		return err
	}
}

func runProcesses(ctx context.Context, timeout time.Duration, close closeFunc, processes ...process) error {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	runCtx, cancel := context.WithCancel(ctx)
	results := make(chan error, len(processes))
	for _, run := range processes {
		go func() { results <- run(runCtx) }()
	}

	var (
		runErr    error
		completed int
	)
	select {
	case <-ctx.Done():
	case err := <-results:
		completed++
		if err == nil {
			runErr = errors.New("required process stopped unexpectedly")
		} else if !errors.Is(err, context.Canceled) {
			runErr = err
		}
	}
	cancel()

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), timeout)
	defer shutdownCancel()
	for completed < len(processes) {
		select {
		case err := <-results:
			completed++
			if err != nil && !errors.Is(err, context.Canceled) {
				runErr = errors.Join(runErr, err)
			}
		case <-shutdownCtx.Done():
			return errors.Join(runErr, shutdownCtx.Err())
		}
	}
	if close == nil {
		return runErr
	}
	closeResult := make(chan error, 1)
	go func() { closeResult <- close(shutdownCtx) }()
	select {
	case err := <-closeResult:
		return errors.Join(runErr, err)
	case <-shutdownCtx.Done():
		return errors.Join(runErr, shutdownCtx.Err())
	}
}

func buildAPI(ctx context.Context, cfg config.Config) (apiComponents, error) {
	db, err := openDatabase(ctx, cfg)
	if err != nil {
		return apiComponents{}, err
	}
	if err := store.ValidateKeyReferences(ctx, db, nil, cfg.HashKeys); err != nil {
		_ = db.Close()
		return apiComponents{}, fmt.Errorf("validate notification hash keys: %w", err)
	}
	publisher, err := queue.NewServiceBus(serviceBusConfig(cfg))
	if err != nil {
		_ = db.Close()
		return apiComponents{}, fmt.Errorf("create publisher: %w", err)
	}
	repository := store.NewWithHashKeys(db, cfg.HashKeys).WithDeliveryEvidence(cfg.ExposeDeliveryEvidence)
	notificationService := service.New(repository, service.Config{
		EmailProvider:           cfg.EmailProvider,
		GraphMailboxID:          cfg.Graph.SenderUserID,
		ActiveEncryptionKeyID:   cfg.ActiveEncryptionKeyID,
		EncryptionKeys:          cfg.EncryptionKeys,
		ActiveHashKeyID:         cfg.ActiveHashKeyID,
		HashKeys:                cfg.HashKeys,
		NotificationsDisabled:   cfg.NotificationsDisabled,
		EmailPaused:             cfg.EmailPaused,
		RegistrationMailEnabled: cfg.RegistrationMailEnabled,
		AnnualFeesEnabled:       cfg.AnnualFeesEnabled,
		RateLimits:              service.DefaultRateLimits(cfg.TemplateDailyLimit),
	})
	cleanup := accountcleanup.New(db, cfg.HashKeys)
	handler := httpapi.New(
		notificationService,
		db,
		cfg.AllowedCallers,
		cfg.AllowDevCallerHeader,
		cleanup,
	)
	dispatcher := outbox.NewWithEmailPaused(db, publisher, cfg.EmailPaused)
	retentionWorker := retention.New(db)
	var private process
	if cfg.EngagementStatusToken != "" || cfg.AccountPrivateToken != "" || cfg.EngagementSendToken != "" || cfg.OperationsSendToken != "" {
		privateHandler := httpapi.NewPrivateHandler(notificationService, cleanup, httpapi.PrivateCredentials{
			OperationsSend: cfg.OperationsSendToken, Account: cfg.AccountPrivateToken, EngagementSend: cfg.EngagementSendToken, EngagementStatus: cfg.EngagementStatusToken,
		})
		private = httpProcess(strconv.Itoa(config.EngagementStatusPort), privateHandler, cfg.ShutdownTimeout)
	}

	stopPoolStats := dbphase.StartPoolStats(ctx, db.Stats)
	return apiComponents{
		private:   private,
		monitor:   monitorAPDependencies(db),
		http:      httpProcess(cfg.Port, handler, cfg.ShutdownTimeout),
		outbox:    dispatcher.Run,
		retention: retentionWorker.Run,
		close: func(ctx context.Context) error {
			stopPoolStats()
			return errors.Join(publisher.Close(ctx), db.Close())
		},
	}, nil
}

func buildWorker(ctx context.Context, cfg config.Config) (workerComponents, error) {
	var emailProvider providers.Provider
	switch cfg.EmailProvider {
	case "ses":
		ses, err := providers.NewSES(cfg.SES)
		if err != nil {
			return workerComponents{}, fmt.Errorf("validate SES config: %w", err)
		}
		emailProvider = ses
	case "graph":
		// Graph delivery is bound to each persisted mailbox pin.
	default:
		smtpConfig := providers.SMTPConfig{
			Addr:     cfg.SMTPAddr,
			Username: cfg.SMTPUsername,
			Password: cfg.SMTPPassword,
			From:     cfg.SMTPFrom,
			FromName: cfg.SMTPFromName,
			Logger:   log.New(os.Stdout, "", log.LstdFlags),
		}
		if err := providers.ValidateSMTPConfig(smtpConfig); err != nil {
			return workerComponents{}, fmt.Errorf("validate SMTP config: %w", err)
		}
		emailProvider = providers.NewSMTP(smtpConfig)
	}
	var graph *providers.Graph
	if cfg.GraphWorkerEnabled {
		graphConfig := cfg.Graph
		graphConfig.Logger = log.New(os.Stdout, "", log.LstdFlags)
		var err error
		graph, err = providers.NewGraph(graphConfig)
		if err != nil {
			return workerComponents{}, err
		}
	}
	webPushConfig := providers.WebPushConfig{
		PublicKey: cfg.VAPIDPublicKey, PrivateKey: cfg.VAPIDPrivateKey,
		Subject: cfg.VAPIDSubject, Logger: log.New(os.Stdout, "", log.LstdFlags),
	}
	if err := providers.ValidateWebPushConfig(webPushConfig); err != nil {
		return workerComponents{}, fmt.Errorf("validate Web Push config: %w", err)
	}
	db, err := openDatabase(ctx, cfg)
	if err != nil {
		return workerComponents{}, err
	}
	if err := store.ValidateKeyReferences(ctx, db, cfg.EncryptionKeys, nil); err != nil {
		_ = db.Close()
		return workerComponents{}, fmt.Errorf("validate notification encryption keys: %w", err)
	}
	consumer, err := queue.NewServiceBusConsumer(serviceBusConfig(cfg))
	if err != nil {
		_ = db.Close()
		return workerComponents{}, fmt.Errorf("create consumer: %w", err)
	}
	var feedbackProcess process
	if cfg.SESFeedbackQueueURL != "" {
		credentials, err := providers.NewFederatedCredentials(cfg.SES)
		if err != nil {
			_ = consumer.Close(ctx)
			_ = db.Close()
			return workerComponents{}, err
		}
		feedbackConfig, err := cfg.FeedbackConfig()
		if err != nil {
			_ = consumer.Close(ctx)
			_ = db.Close()
			return workerComponents{}, err
		}
		feedback, err := sesfeedback.New(feedbackConfig, credentials, sesfeedback.Store{DB: db})
		if err != nil {
			_ = consumer.Close(ctx)
			_ = db.Close()
			return workerComponents{}, err
		}
		feedbackProcess = feedback.Run
	}
	deliveryProviders := map[string]providers.Provider{"web_push": providers.NewWebPush(webPushConfig)}
	if emailProvider != nil {
		deliveryProviders["email"] = emailProvider
	}
	deliveryWorker := worker.NewWithProviders(db, deliveryProviders, cfg.EncryptionKeys).WithBookingTestPortal(cfg.BookingTestPortal).WithEmailLimits(db, worker.EmailLimits{
		PerMinute: cfg.SMTPEmailsPerMinute, PerHour: cfg.SMTPEmailsPerHour,
		ReserveMinute: cfg.SMTPReservePerMinute, ReserveHour: cfg.SMTPReservePerHour,
		GraphDailyBudget: cfg.GraphDailyBudget, GraphDailyReserve: cfg.GraphDailyReserve,
	}).WithEligibilityChecker(eligibilityclient.New(cfg.WorkerEligibilityToken)).WithEmailPaused(cfg.EmailPaused)
	if graph != nil {
		deliveryWorker.WithGraphEmailProvider(graph)
	}

	stopPoolStats := dbphase.StartPoolStats(ctx, db.Stats)
	return workerComponents{
		monitor:  monitorDependencies(db),
		feedback: feedbackProcess,
		http:     httpProcess(cfg.Port, workerHealthHandler(db), cfg.ShutdownTimeout),
		consumer: func(ctx context.Context) error {
			return consumer.Run(ctx, deliveryWorker.Process)
		},
		close: func(ctx context.Context) error {
			stopPoolStats()
			return errors.Join(consumer.Close(ctx), db.Close())
		},
	}, nil
}

func runMigrations(ctx context.Context, cfg config.Config) error {
	db, err := database.Open(cfg)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer db.Close()
	if err := jobidentity.Check(ctx, db, "notification_migrate", 1); err != nil {
		return err
	}
	if err := migrations.Run(ctx, db); err != nil {
		return fmt.Errorf("run migrations: %w", err)
	}
	return nil
}

func openDatabase(ctx context.Context, cfg config.Config) (*sql.DB, error) {
	db, err := database.OpenRuntime(cfg)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return db, nil
}

func serviceBusConfig(cfg config.Config) queue.ServiceBusConfig {
	return queue.ServiceBusConfig{
		NamespaceFQDN:    cfg.ServiceBusNamespace,
		ConnectionString: cfg.ServiceBusConnectionString,
		QueueName:        cfg.ServiceBusQueueName,
	}
}

func httpProcess(port string, handler http.Handler, timeout time.Duration) process {
	return func(ctx context.Context) error {
		server := &http.Server{
			Addr:              ":" + port,
			Handler:           telemetry.Handler(handler),
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       15 * time.Second,
			WriteTimeout:      30 * time.Second,
			IdleTimeout:       60 * time.Second,
		}
		serverResult := make(chan error, 1)
		go func() { serverResult <- server.ListenAndServe() }()

		select {
		case err := <-serverResult:
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		case <-ctx.Done():
			return shutdownHTTPServer(ctx, server, serverResult, timeout)
		}
	}
}

func shutdownHTTPServer(
	ctx context.Context,
	server *http.Server,
	serverResult <-chan error,
	timeout time.Duration,
) error {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	shutdownErr := server.Shutdown(shutdownCtx)
	var closeErr error
	if shutdownErr != nil {
		closeErr = normalizeHTTPServerError(server.Close())
	}

	select {
	case serverErr := <-serverResult:
		if err := errors.Join(
			shutdownErr,
			closeErr,
			normalizeHTTPServerError(serverErr),
		); err != nil {
			return err
		}
		return ctx.Err()
	case <-shutdownCtx.Done():
		closeErr = errors.Join(closeErr, normalizeHTTPServerError(server.Close()))
		var serverErr error
		select {
		case result := <-serverResult:
			serverErr = normalizeHTTPServerError(result)
		default:
		}
		return errors.Join(shutdownCtx.Err(), shutdownErr, closeErr, serverErr)
	}
}

func normalizeHTTPServerError(err error) error {
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func workerHealthHandler(db *sql.DB) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		writeStatus(w, http.StatusOK, "healthy")
	})
	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) {
		if db == nil {
			writeStatus(w, http.StatusServiceUnavailable, "not_ready")
			return
		}
		writeStatus(w, http.StatusOK, "ready")
	})
	return mux
}

func writeStatus(w http.ResponseWriter, status int, value string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": value})
}

func monitorDependencies(db *sql.DB) process {
	return func(ctx context.Context) error {
		dependencyhealth.Run(ctx, dependencyhealth.Check{Name: "db", Ping: db.PingContext})
		return nil
	}
}

func monitorAPDependencies(db *sql.DB) process {
	return func(ctx context.Context) error {
		dependencyhealth.RunAP(ctx, dependencyhealth.Check{Name: "db", Ping: db.PingContext})
		return nil
	}
}

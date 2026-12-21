package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"document-srv/internal/adapter/llm"
	"document-srv/internal/adapter/postgres"
	"document-srv/internal/adapter/storage"
	"document-srv/internal/config"
	"document-srv/internal/domain"
	"document-srv/internal/observability"
	"document-srv/internal/service"
	workertransport "document-srv/internal/transport/worker"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		slog.Error("failed to load config", "error", err)
		os.Exit(1)
	}

	logger := newLogger(cfg.LogLevel)
	reporter := observability.NewReporter(logger, cfg.ErrorWebhookURL)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		reporter.Report(ctx, err, map[string]any{"stage": "db_connect"})
		os.Exit(1)
	}
	defer pool.Close()

	// In production, run cmd/migrate as a one-off step before starting new containers.
	if cfg.AutoMigrate {
		if err := postgres.Migrate(ctx, pool); err != nil {
			reporter.Report(ctx, err, map[string]any{"stage": "auto_migrate"})
			os.Exit(1)
		}
	}

	store, err := storage.NewS3Store(ctx, storage.S3Config{
		Endpoint:       cfg.S3Endpoint,
		PublicEndpoint: cfg.S3PublicEndpoint,
		Region:         cfg.S3Region,
		Bucket:         cfg.S3Bucket,
		AccessKey:      cfg.S3AccessKey,
		SecretKey:      cfg.S3SecretKey,
		ForcePathStyle: cfg.S3ForcePathStyle,
	})
	if err != nil {
		reporter.Report(ctx, err, map[string]any{"stage": "s3_init"})
		os.Exit(1)
	}

	validator, err := llm.NewSchemaValidator(llm.ExtractionJSONSchema)
	if err != nil {
		reporter.Report(ctx, err, map[string]any{"stage": "schema_compile"})
		os.Exit(1)
	}

	var extractor service.LLMExtractor
	switch cfg.LLMProvider {
	case "fake":
		extractor = llm.NewFakeExtractor(validator, llm.FakeResponse{})
	default:
		logger.Error("unsupported LLM_PROVIDER", "provider", cfg.LLMProvider)
		os.Exit(1)
	}

	txManager := postgres.NewTxManager(pool)
	docRepo := postgres.NewDocumentRepo(pool)
	newID := func() domain.ID { return domain.ID(uuid.NewString()) }
	processSvc := service.NewProcessService(
		txManager,
		docRepo,
		docRepo,
		store,
		extractor,
		llm.ExtractionJSONSchema,
		newID,
		time.Now,
		logger,
	)

	workers := river.NewWorkers()
	river.AddWorker(workers, workertransport.NewExtractWorker(processSvc, reporter))

	riverClient, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Queues: map[string]river.QueueConfig{
			river.QueueDefault: {MaxWorkers: cfg.WorkerQueues},
		},
		Workers: workers,
		Logger:  logger,
	})
	if err != nil {
		reporter.Report(ctx, err, map[string]any{"stage": "river_init"})
		os.Exit(1)
	}

	if err := riverClient.Start(ctx); err != nil {
		reporter.Report(ctx, err, map[string]any{"stage": "river_start"})
		os.Exit(1)
	}
	logger.Info("worker started", "env", cfg.Env, "llm_provider", cfg.LLMProvider, "concurrency", cfg.WorkerQueues)

	<-ctx.Done()
	logger.Info("worker shutting down gracefully")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := riverClient.Stop(shutdownCtx); err != nil {
		reporter.Report(shutdownCtx, err, map[string]any{"stage": "river_shutdown"})
	}
	logger.Info("worker stopped")
}

func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	switch level {
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: lvl}))
}

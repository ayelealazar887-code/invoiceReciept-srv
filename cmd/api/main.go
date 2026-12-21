package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"document-srv/internal/adapter/export"
	"document-srv/internal/adapter/postgres"
	"document-srv/internal/adapter/storage"
	"document-srv/internal/config"
	"document-srv/internal/domain"
	"document-srv/internal/observability"
	"document-srv/internal/service"
	httptransport "document-srv/internal/transport/http"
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

	// API server only enqueues jobs (insert-only River client).
	riverClient, err := river.NewClient(riverpgxv5.New(pool), &river.Config{})
	if err != nil {
		reporter.Report(ctx, err, map[string]any{"stage": "river_init"})
		os.Exit(1)
	}

	txManager := postgres.NewTxManager(pool)
	docRepo := postgres.NewDocumentRepo(pool)
	jobQueue := postgres.NewRiverJobQueue(riverClient, cfg.WorkerMaxTries)
	newID := func() domain.ID { return domain.ID(uuid.NewString()) }
	now := time.Now

	uploadSvc := service.NewUploadService(txManager, docRepo, store, jobQueue, newID, now, logger)
	reviewSvc := service.NewReviewService(docRepo, docRepo, store, cfg.PresignTTL, newID, now)
	exportSvc := service.NewExportService(docRepo, export.NewCSVExporter(), export.NewXLSXExporter())

	handlers := httptransport.NewHandlers(uploadSvc, reviewSvc, exportSvc)
	router := httptransport.NewRouterWithOptions(handlers, httptransport.RouterOptions{
		Logger:      logger,
		RateLimiter: httptransport.NewRateLimiter(cfg.RateLimitRPS, cfg.RateLimitBurst),
		ReadyCheck:  pool.Ping,
	})

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		logger.Info("api server starting", "addr", cfg.HTTPAddr, "env", cfg.Env)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			reporter.Report(ctx, err, map[string]any{"stage": "http_serve"})
			stop()
		}
	}()

	<-ctx.Done()
	logger.Info("api server shutting down gracefully")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		reporter.Report(shutdownCtx, err, map[string]any{"stage": "http_shutdown"})
	}
	logger.Info("api server stopped")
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

package http

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

// ReadinessCheck returns nil when dependencies (e.g. Postgres) are ready to serve traffic.
type ReadinessCheck func(ctx context.Context) error

type RouterOptions struct {
	Logger      *slog.Logger
	RateLimiter *RateLimiter
	ReadyCheck  ReadinessCheck
}

func NewRouter(h *Handlers, logger *slog.Logger) http.Handler {
	return NewRouterWithOptions(h, RouterOptions{Logger: logger})
}

func NewRouterWithOptions(h *Handlers, opts RouterOptions) http.Handler {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(middleware.Recoverer)
	r.Use(SecurityHeadersMiddleware)
	r.Use(SlogMiddleware(logger))

	// Liveness probe (process alive, no external calls).
	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	// Readiness probe (checks Postgres connectivity).
	r.Get("/readyz", func(w http.ResponseWriter, req *http.Request) {
		if opts.ReadyCheck != nil {
			ctx, cancel := context.WithTimeout(req.Context(), 2*time.Second)
			defer cancel()
			if err := opts.ReadyCheck(ctx); err != nil {
				writeError(w, http.StatusServiceUnavailable, "NOT_READY", "dependency check failed")
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
	})

	r.Route("/v1", func(r chi.Router) {
		r.Use(OrgMiddleware)
		r.Use(RateLimitMiddleware(opts.RateLimiter))
		r.Post("/documents", h.Upload)
		r.Get("/documents", h.List)
		r.Get("/documents/export", h.Export)
		r.Get("/documents/{id}", h.Get)
		r.Get("/documents/{id}/download-url", h.DownloadURL)
		r.Put("/documents/{id}", h.Update)
		r.Post("/documents/{id}/approve", h.Approve)
	})

	return r
}

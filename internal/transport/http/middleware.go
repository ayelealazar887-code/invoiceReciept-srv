package http

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5/middleware"

	"document-srv/internal/domain"
)

type orgCtxKey struct{}

const OrgIDHeader = "X-Organization-ID"
const ReviewerHeader = "X-User-ID"

// OrgMiddleware extracts the tenant organization ID from X-Organization-ID.
// Replace this middleware with JWT/session auth in production.
func OrgMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := strings.TrimSpace(r.Header.Get(OrgIDHeader))
		if raw == "" {
			writeError(w, http.StatusUnauthorized, "MISSING_ORG_ID", "X-Organization-ID header is required")
			return
		}
		ctx := context.WithValue(r.Context(), orgCtxKey{}, domain.ID(raw))
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func orgIDFromContext(ctx context.Context) domain.ID {
	id, _ := ctx.Value(orgCtxKey{}).(domain.ID)
	return id
}

// SecurityHeadersMiddleware sets defensive response headers on all API responses
// (defense-in-depth behind Caddy).
func SecurityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// SlogMiddleware emits structured request logs using slog.
func SlogMiddleware(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			start := time.Now()
			next.ServeHTTP(ww, r)
			logger.InfoContext(r.Context(), "http request",
				"request_id", middleware.GetReqID(r.Context()),
				"method", r.Method,
				"path", r.URL.Path,
				"status", ww.Status(),
				"bytes", ww.BytesWritten(),
				"duration_ms", time.Since(start).Milliseconds(),
				"org_id", orgIDFromContext(r.Context()),
			)
		})
	}
}

type bucket struct {
	tokens   float64
	lastSeen time.Time
}

// RateLimiter implements a per-key token bucket rate limiter using only Go stdlib.
type RateLimiter struct {
	rps       float64
	burst     float64
	mu        sync.Mutex
	buckets   map[string]*bucket
	lastSweep time.Time
}

func NewRateLimiter(rps float64, burst int) *RateLimiter {
	if rps <= 0 {
		rps = 10
	}
	if burst < 1 {
		burst = 20
	}
	return &RateLimiter{
		rps:       rps,
		burst:     float64(burst),
		buckets:   make(map[string]*bucket),
		lastSweep: time.Now(),
	}
}

func (rl *RateLimiter) Allow(key string, now time.Time) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	// Periodically evict stale entries to keep memory bounded.
	if now.Sub(rl.lastSweep) > 5*time.Minute {
		cutoff := now.Add(-10 * time.Minute)
		for k, b := range rl.buckets {
			if b.lastSeen.Before(cutoff) {
				delete(rl.buckets, k)
			}
		}
		rl.lastSweep = now
	}

	b, ok := rl.buckets[key]
	if !ok {
		rl.buckets[key] = &bucket{tokens: rl.burst - 1, lastSeen: now}
		return true
	}

	elapsed := now.Sub(b.lastSeen).Seconds()
	if elapsed > 0 {
		b.tokens = min(rl.burst, b.tokens+elapsed*rl.rps)
	}
	b.lastSeen = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// RateLimitMiddleware limits requests per organization ID (or client IP when unauthenticated).
func RateLimitMiddleware(rl *RateLimiter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if rl == nil {
				next.ServeHTTP(w, r)
				return
			}
			key := string(orgIDFromContext(r.Context()))
			if key == "" {
				host, _, err := net.SplitHostPort(r.RemoteAddr)
				if err == nil {
					key = "ip:" + host
				} else {
					key = "ip:" + r.RemoteAddr
				}
			} else {
				key = "org:" + key
			}
			if !rl.Allow(key, time.Now()) {
				w.Header().Set("Retry-After", "1")
				writeError(w, http.StatusTooManyRequests, "RATE_LIMITED", "too many requests")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

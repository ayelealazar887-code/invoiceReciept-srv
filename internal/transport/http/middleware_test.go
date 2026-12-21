package http

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRateLimiterBlocksBurstOverflowAndRefills(t *testing.T) {
	rl := NewRateLimiter(2, 2)
	base := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	if !rl.Allow("org:a", base) {
		t.Fatal("expected 1st request in burst to be allowed")
	}
	if !rl.Allow("org:a", base) {
		t.Fatal("expected 2nd request in burst to be allowed")
	}
	if rl.Allow("org:a", base) {
		t.Fatal("expected 3rd immediate request to be rejected")
	}
	// Separate org has its own bucket.
	if !rl.Allow("org:b", base) {
		t.Fatal("expected org:b to be allowed independently")
	}
	// After 500ms at 2 req/s, 1 token has refilled.
	if !rl.Allow("org:a", base.Add(500*time.Millisecond)) {
		t.Fatal("expected refill after 500ms")
	}
}

func TestReadyzReflectsDependencyState(t *testing.T) {
	r := NewRouterWithOptions(NewHandlers(nil, nil, nil), RouterOptions{
		ReadyCheck: func(context.Context) error { return errors.New("db down") },
	})
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when ready check fails, got %d", rec.Code)
	}
	if rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("missing X-Frame-Options security header")
	}

	req = httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on liveness /healthz even when db is down, got %d", rec.Code)
	}
}

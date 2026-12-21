package observability

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"
)

// Reporter logs errors via slog and optionally posts JSON payloads to an error-tracking webhook
// (e.g., Sentry/GlitchTip/Slack relay).
type Reporter struct {
	logger     *slog.Logger
	webhookURL string
	client     *http.Client
}

func NewReporter(logger *slog.Logger, webhookURL string) *Reporter {
	if logger == nil {
		logger = slog.Default()
	}
	return &Reporter{
		logger:     logger,
		webhookURL: webhookURL,
		client:     &http.Client{Timeout: 5 * time.Second},
	}
}

func (r *Reporter) Report(ctx context.Context, err error, attrs map[string]any) {
	if err == nil {
		return
	}
	logArgs := []any{"error", err.Error()}
	for k, v := range attrs {
		logArgs = append(logArgs, k, v)
	}
	r.logger.ErrorContext(ctx, "reported error", logArgs...)

	if r.webhookURL == "" {
		return
	}
	payload := map[string]any{
		"timestamp": time.Now().UTC().Format(time.RFC3339),
		"error":     err.Error(),
		"attrs":     attrs,
	}
	body, mErr := json.Marshal(payload)
	if mErr != nil {
		return
	}
	req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, r.webhookURL, bytes.NewReader(body))
	if reqErr != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, doErr := r.client.Do(req)
	if doErr != nil {
		r.logger.WarnContext(ctx, "failed to send error webhook", "error", doErr)
		return
	}
	_ = resp.Body.Close()
}

package domain

import "time"

type UsageStatus string

const (
	UsageSucceeded     UsageStatus = "succeeded"
	UsageFailed        UsageStatus = "failed"
	UsageSchemaInvalid UsageStatus = "schema_invalid"
)

// UsageRecord tracks token usage and exact integer cost (micro-units) for one LLM attempt.
type UsageRecord struct {
	ID               ID
	OrganizationID   ID
	DocumentID       ID
	IdempotencyKey   string
	Provider         string
	Model            string
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
	CostMicros       int64  // 1_000_000 micros = 1.00 major unit (e.g. $0.001234 = 1234)
	CostCurrency     string // ISO-4217 code (e.g. "USD")
	LatencyMs        int
	Status           UsageStatus
	ErrorMessage     *string
	CreatedAt        time.Time
}

// UsageTotals aggregates token usage and cost across all attempts for a document.
type UsageTotals struct {
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
	CostMicros       int64
	CostCurrency     string
	AttemptCount     int
}

package llm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	"document-srv/internal/service"
)

// FakeResponse configures what FakeExtractor returns for a matching input.
type FakeResponse struct {
	RawJSON          []byte
	Err              error
	Provider         string
	Model            string
	PromptTokens     int
	CompletionTokens int
	CostMicros       int64
	CostCurrency     string
}

// FakeExtractor is a deterministic service.LLMExtractor for tests and the vertical slice.
// It validates every returned JSON payload through SchemaValidator just like a real adapter.
type FakeExtractor struct {
	validator *SchemaValidator

	mu          sync.Mutex
	bySHA256    map[string]FakeResponse
	defaultResp FakeResponse
	calls       int
}

func NewFakeExtractor(validator *SchemaValidator, defaultResp FakeResponse) *FakeExtractor {
	if defaultResp.Provider == "" {
		defaultResp.Provider = "fake"
	}
	if defaultResp.Model == "" {
		defaultResp.Model = "fake-extractor-v1"
	}
	if defaultResp.CostCurrency == "" {
		defaultResp.CostCurrency = "USD"
	}
	if defaultResp.RawJSON == nil && defaultResp.Err == nil {
		defaultResp.RawJSON = DefaultSampleExtractionJSON
	}
	if defaultResp.PromptTokens == 0 && defaultResp.CompletionTokens == 0 {
		defaultResp.PromptTokens = 420
		defaultResp.CompletionTokens = 180
		defaultResp.CostMicros = 1250
	}
	return &FakeExtractor{
		validator:   validator,
		bySHA256:    make(map[string]FakeResponse),
		defaultResp: defaultResp,
	}
}

// RegisterByContent registers a fixture response keyed by the SHA-256 of the input bytes.
func (f *FakeExtractor) RegisterByContent(data []byte, resp FakeResponse) {
	sum := sha256.Sum256(data)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bySHA256[hex.EncodeToString(sum[:])] = resp
}

// Calls returns how many times Extract was invoked.
func (f *FakeExtractor) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *FakeExtractor) Extract(ctx context.Context, in service.ExtractionInput) (service.ExtractionResult, error) {
	if err := ctx.Err(); err != nil {
		return service.ExtractionResult{}, err
	}

	start := time.Now()
	sum := sha256.Sum256(in.Data)
	key := hex.EncodeToString(sum[:])

	f.mu.Lock()
	f.calls++
	resp, ok := f.bySHA256[key]
	if !ok {
		resp = f.defaultResp
	}
	f.mu.Unlock()

	if resp.Provider == "" {
		resp.Provider = "fake"
	}
	if resp.Model == "" {
		resp.Model = "fake-extractor-v1"
	}
	if resp.CostCurrency == "" {
		resp.CostCurrency = "USD"
	}

	baseResult := service.ExtractionResult{
		RawJSON:          resp.RawJSON,
		Provider:         resp.Provider,
		Model:            resp.Model,
		PromptTokens:     resp.PromptTokens,
		CompletionTokens: resp.CompletionTokens,
		TotalTokens:      resp.PromptTokens + resp.CompletionTokens,
		CostMicros:       resp.CostMicros,
		CostCurrency:     resp.CostCurrency,
		Latency:          time.Since(start),
	}

	if resp.Err != nil {
		return baseResult, resp.Err
	}

	// Enforce schema validation identically to a real provider adapter.
	validator := f.validator
	if len(in.JSONSchema) > 0 && validator == nil {
		var err error
		validator, err = NewSchemaValidator(in.JSONSchema)
		if err != nil {
			return baseResult, fmt.Errorf("compile validator: %w", err)
		}
	}
	if validator != nil {
		fields, err := validator.ValidateAndParse(resp.RawJSON)
		if err != nil {
			return baseResult, err
		}
		baseResult.Fields = fields
	}

	return baseResult, nil
}

// DefaultSampleExtractionJSON is a valid balanced invoice payload used by the fake adapter.
var DefaultSampleExtractionJSON = []byte(`{
  "kind": "invoice",
  "currency": "USD",
  "vendor_name": "Acme Cloud Hosting",
  "vendor_tax_id": "US-12-3456789",
  "invoice_number": "INV-2026-0001",
  "issue_date": "2026-12-01",
  "due_date": "2026-12-31",
  "subtotal_minor": 12500,
  "tax_minor": 1000,
  "discount_minor": 0,
  "total_minor": 13500,
  "line_items": [
    {
      "description": "Compute instance (hours)",
      "quantity": "100",
      "unit_price_minor": 100,
      "tax_minor": 800,
      "amount_minor": 10000
    },
    {
      "description": "Object storage (GB-month)",
      "quantity": "250",
      "unit_price_minor": 10,
      "tax_minor": 200,
      "amount_minor": 2500
    }
  ]
}`)

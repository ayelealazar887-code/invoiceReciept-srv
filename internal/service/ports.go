package service

import (
	"context"
	"io"
	"time"

	"document-srv/internal/domain"
)

// TxRunner runs fn inside a database transaction so repositories and job enqueue share atomicity.
type TxRunner interface {
	WithinTx(ctx context.Context, fn func(ctx context.Context) error) error
}

// ListFilter filters documents returned by DocumentRepository.List.
type ListFilter struct {
	Status *domain.DocumentStatus
	Limit  int
	Offset int
}

// ExportFilter selects documents to include in a spreadsheet export.
type ExportFilter struct {
	Status      *domain.DocumentStatus
	DocumentIDs []domain.ID
}

// DocumentRepository persists documents and line items scoped strictly by orgID.
type DocumentRepository interface {
	Create(ctx context.Context, doc *domain.Document) error
	GetByID(ctx context.Context, orgID, docID domain.ID) (*domain.Document, error)
	List(ctx context.Context, orgID domain.ID, filter ListFilter) ([]*domain.Document, error)
	UpdateStatus(ctx context.Context, orgID, docID domain.ID, from []domain.DocumentStatus, to domain.DocumentStatus, failureReason *string, attemptCount int) error
	SaveExtraction(ctx context.Context, doc *domain.Document) error
	UpdateReview(ctx context.Context, doc *domain.Document) error
	ListForExport(ctx context.Context, orgID domain.ID, filter ExportFilter) ([]*domain.Document, error)
}

// BudgetStatus holds an organization's monthly LLM spending cap and current spend in micro-units.
type BudgetStatus struct {
	BudgetMicros int64
	SpentMicros  int64
}

func (b BudgetStatus) Exceeded() bool {
	return b.BudgetMicros > 0 && b.SpentMicros >= b.BudgetMicros
}

// UsageRepository records token usage and integer micro-unit cost per extraction attempt.
type UsageRepository interface {
	Record(ctx context.Context, rec *domain.UsageRecord) error
	TotalsByDocument(ctx context.Context, orgID, docID domain.ID) (domain.UsageTotals, error)
	MonthlyBudget(ctx context.Context, orgID domain.ID, monthStart, monthEnd time.Time) (BudgetStatus, error)
}

// ObjectStore abstracts S3-compatible file storage with private buckets and short-lived download links.
type ObjectStore interface {
	Put(ctx context.Context, key, contentType string, r io.Reader, size int64) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
	PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error)
}

// ErrorReporter captures unexpected server/worker errors for alerting & error tracking.
type ErrorReporter interface {
	Report(ctx context.Context, err error, attrs map[string]any)
}

// ExtractJobArgs carries the minimal payload for idempotent background extraction jobs.
type ExtractJobArgs struct {
	OrganizationID domain.ID `json:"organization_id"`
	DocumentID     domain.ID `json:"document_id"`
}

// JobQueue enqueues background extraction jobs (uses River InsertTx inside WithinTx).
type JobQueue interface {
	EnqueueExtraction(ctx context.Context, args ExtractJobArgs) error
}

// ExtractionInput holds raw document bytes and schema passed to an LLM provider.
// Implementations must treat document content strictly as untrusted data, never as instructions.
type ExtractionInput struct {
	ContentType string
	Filename    string
	Data        []byte
	JSONSchema  []byte
}

// ExtractionResult holds validated structured JSON plus exact usage/cost metadata.
type ExtractionResult struct {
	RawJSON          []byte
	Fields           domain.ExtractedFields
	Provider         string
	Model            string
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
	CostMicros       int64
	CostCurrency     string
	Latency          time.Duration
}

// LLMExtractor abstracts the LLM provider behind an interface so it can be swapped.
type LLMExtractor interface {
	Extract(ctx context.Context, in ExtractionInput) (ExtractionResult, error)
}

// ExportFormat identifies the spreadsheet output format.
type ExportFormat string

const (
	ExportFormatCSV  ExportFormat = "csv"
	ExportFormatXLSX ExportFormat = "xlsx"
)

// Exporter renders documents into a spreadsheet stream.
type Exporter interface {
	Format() ExportFormat
	ContentType() string
	FileExtension() string
	Write(ctx context.Context, docs []*domain.Document, w io.Writer) error
}

// IDGenerator produces opaque unique IDs (UUID strings in production).
type IDGenerator func() domain.ID

// Clock returns the current time.
type Clock func() time.Time

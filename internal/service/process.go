package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"document-srv/internal/domain"
)

type ProcessInput struct {
	OrganizationID domain.ID
	DocumentID     domain.ID
	IdempotencyKey string
	Attempt        int
	MaxAttempts    int
}

type ProcessService struct {
	tx     TxRunner
	docs   DocumentRepository
	usage  UsageRepository
	store  ObjectStore
	llm    LLMExtractor
	schema []byte
	newID  IDGenerator
	now    Clock
	logger *slog.Logger
}

func NewProcessService(
	tx TxRunner,
	docs DocumentRepository,
	usage UsageRepository,
	store ObjectStore,
	llm LLMExtractor,
	schema []byte,
	newID IDGenerator,
	now Clock,
	logger *slog.Logger,
) *ProcessService {
	if logger == nil {
		logger = slog.Default()
	}
	return &ProcessService{
		tx:     tx,
		docs:   docs,
		usage:  usage,
		store:  store,
		llm:    llm,
		schema: schema,
		newID:  newID,
		now:    now,
		logger: logger,
	}
}

// Process runs idempotent extraction for a document.
// If the document is already needs_review or approved, it returns nil without re-calling the LLM.
// On terminal failure (Attempt >= MaxAttempts), the document is marked failed.
func (s *ProcessService) Process(ctx context.Context, in ProcessInput) error {
	if in.OrganizationID.IsEmpty() {
		return domain.ErrMissingOrgID
	}
	if in.DocumentID.IsEmpty() {
		return fmt.Errorf("%w: document ID is required", domain.ErrInvalidInput)
	}
	if in.Attempt <= 0 {
		in.Attempt = 1
	}
	if in.MaxAttempts <= 0 {
		in.MaxAttempts = 1
	}
	if in.IdempotencyKey == "" {
		in.IdempotencyKey = fmt.Sprintf("%s:attempt:%d", in.DocumentID, in.Attempt)
	}

	doc, err := s.docs.GetByID(ctx, in.OrganizationID, in.DocumentID)
	if err != nil {
		return err
	}

	// Idempotency guard: never re-extract or overwrite reviewed/approved documents.
	if doc.Status == domain.StatusNeedsReview || doc.Status == domain.StatusApproved {
		s.logger.InfoContext(ctx, "skipping already processed document",
			"org_id", in.OrganizationID,
			"document_id", in.DocumentID,
			"status", doc.Status,
		)
		return nil
	}

	// Enforce monthly LLM spending cap per organization before calling any LLM.
	monthStart, monthEnd := monthBoundsUTC(s.now())
	budget, err := s.usage.MonthlyBudget(ctx, in.OrganizationID, monthStart, monthEnd)
	if err != nil {
		return fmt.Errorf("check monthly LLM budget: %w", err)
	}
	if budget.Exceeded() {
		reason := fmt.Sprintf("%s (spent %d >= limit %d %s micros)",
			domain.ErrBudgetExceeded.Error(), budget.SpentMicros, budget.BudgetMicros, "USD")
		_ = s.docs.UpdateStatus(
			ctx,
			in.OrganizationID,
			in.DocumentID,
			[]domain.DocumentStatus{domain.StatusPending, domain.StatusProcessing, domain.StatusFailed},
			domain.StatusFailed,
			&reason,
			doc.AttemptCount,
		)
		s.logger.WarnContext(ctx, "monthly LLM budget exceeded",
			"org_id", in.OrganizationID,
			"document_id", in.DocumentID,
			"spent_micros", budget.SpentMicros,
			"budget_micros", budget.BudgetMicros,
		)
		return domain.ErrBudgetExceeded
	}

	attemptCount := max(doc.AttemptCount+1, in.Attempt)
	err = s.docs.UpdateStatus(
		ctx,
		in.OrganizationID,
		in.DocumentID,
		[]domain.DocumentStatus{domain.StatusPending, domain.StatusProcessing, domain.StatusFailed},
		domain.StatusProcessing,
		nil,
		attemptCount,
	)
	if err != nil {
		if errors.Is(err, domain.ErrInvalidTransition) {
			// Another worker moved it to needs_review/approved concurrently.
			return nil
		}
		return fmt.Errorf("mark document processing: %w", err)
	}

	rc, err := s.store.Get(ctx, doc.StorageKey)
	if err != nil {
		return s.handleFailure(ctx, in, attemptCount, nil, fmt.Errorf("read stored file: %w", err))
	}
	defer func() { _ = rc.Close() }()

	fileBytes, err := io.ReadAll(rc)
	if err != nil {
		return s.handleFailure(ctx, in, attemptCount, nil, fmt.Errorf("read file bytes: %w", err))
	}

	start := s.now()
	result, extractErr := s.llm.Extract(ctx, ExtractionInput{
		ContentType: doc.ContentType,
		Filename:    doc.OriginalFilename,
		Data:        fileBytes,
		JSONSchema:  s.schema,
	})
	if result.Latency == 0 {
		result.Latency = s.now().Sub(start)
	}

	if extractErr != nil {
		return s.handleFailure(ctx, in, attemptCount, &result, fmt.Errorf("llm extract: %w", extractErr))
	}

	// Apply extracted fields and run exact arithmetic validation.
	doc.ApplyFields(result.Fields)
	doc.RawExtraction = result.RawJSON
	doc.FailureReason = nil
	doc.AttemptCount = attemptCount
	doc.Status = domain.StatusNeedsReview
	doc.UpdatedAt = s.now().UTC()

	// Assign IDs to line items.
	for i := range doc.LineItems {
		if doc.LineItems[i].ID.IsEmpty() {
			doc.LineItems[i].ID = s.newID()
		}
	}

	costCurrency := result.CostCurrency
	if costCurrency == "" {
		costCurrency = "USD"
	}
	usageRec := &domain.UsageRecord{
		ID:               s.newID(),
		OrganizationID:   doc.OrganizationID,
		DocumentID:       doc.ID,
		IdempotencyKey:   in.IdempotencyKey,
		Provider:         nonEmptyOr(result.Provider, "unknown"),
		Model:            nonEmptyOr(result.Model, "unknown"),
		PromptTokens:     result.PromptTokens,
		CompletionTokens: result.CompletionTokens,
		TotalTokens:      result.TotalTokens,
		CostMicros:       result.CostMicros,
		CostCurrency:     costCurrency,
		LatencyMs:        int(result.Latency.Milliseconds()),
		Status:           domain.UsageSucceeded,
		CreatedAt:        s.now().UTC(),
	}

	err = s.tx.WithinTx(ctx, func(txCtx context.Context) error {
		if err := s.docs.SaveExtraction(txCtx, doc); err != nil {
			if errors.Is(err, domain.ErrInvalidTransition) {
				return nil
			}
			return fmt.Errorf("save extraction: %w", err)
		}
		if err := s.usage.Record(txCtx, usageRec); err != nil {
			return fmt.Errorf("record usage: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}

	s.logger.InfoContext(ctx, "document extraction complete",
		"org_id", doc.OrganizationID,
		"document_id", doc.ID,
		"provider", usageRec.Provider,
		"model", usageRec.Model,
		"total_tokens", usageRec.TotalTokens,
		"cost_micros", usageRec.CostMicros,
		"flag_count", len(doc.ValidationFlags),
	)
	return nil
}

func (s *ProcessService) handleFailure(
	ctx context.Context,
	in ProcessInput,
	attemptCount int,
	partial *ExtractionResult,
	cause error,
) error {
	reason := cause.Error()
	usageStatus := domain.UsageFailed
	if errors.Is(cause, domain.ErrSchemaInvalid) {
		usageStatus = domain.UsageSchemaInvalid
	}

	targetStatus := domain.StatusPending
	if in.Attempt >= in.MaxAttempts {
		targetStatus = domain.StatusFailed
	}

	var failurePtr *string
	if targetStatus == domain.StatusFailed {
		failurePtr = &reason
	}

	_ = s.tx.WithinTx(ctx, func(txCtx context.Context) error {
		if err := s.docs.UpdateStatus(
			txCtx,
			in.OrganizationID,
			in.DocumentID,
			[]domain.DocumentStatus{domain.StatusProcessing, domain.StatusPending},
			targetStatus,
			failurePtr,
			attemptCount,
		); err != nil {
			s.logger.WarnContext(txCtx, "failed to update document status after extraction error",
				"org_id", in.OrganizationID,
				"document_id", in.DocumentID,
				"error", err,
			)
		}

		if partial != nil && (partial.Provider != "" || partial.TotalTokens > 0 || partial.PromptTokens > 0 || partial.CompletionTokens > 0 || usageStatus == domain.UsageSchemaInvalid) {
			rec := &domain.UsageRecord{
				ID:               s.newID(),
				OrganizationID:   in.OrganizationID,
				DocumentID:       in.DocumentID,
				IdempotencyKey:   in.IdempotencyKey,
				Provider:         nonEmptyOr(partial.Provider, "unknown"),
				Model:            nonEmptyOr(partial.Model, "unknown"),
				PromptTokens:     partial.PromptTokens,
				CompletionTokens: partial.CompletionTokens,
				TotalTokens:      partial.TotalTokens,
				CostMicros:       partial.CostMicros,
				CostCurrency:     nonEmptyOr(partial.CostCurrency, "USD"),
				LatencyMs:        int(max(time.Duration(0), partial.Latency).Milliseconds()),
				Status:           usageStatus,
				ErrorMessage:     &reason,
				CreatedAt:        s.now().UTC(),
			}
			if err := s.usage.Record(txCtx, rec); err != nil {
				s.logger.WarnContext(txCtx, "failed to record usage for failed extraction",
					"org_id", in.OrganizationID,
					"document_id", in.DocumentID,
					"error", err,
				)
			}
		}
		return nil
	})

	s.logger.WarnContext(ctx, "document extraction failed",
		"org_id", in.OrganizationID,
		"document_id", in.DocumentID,
		"attempt", in.Attempt,
		"max_attempts", in.MaxAttempts,
		"terminal", targetStatus == domain.StatusFailed,
		"error", reason,
	)
	return cause
}

func nonEmptyOr(val, fallback string) string {
	if val == "" {
		return fallback
	}
	return val
}

func monthBoundsUTC(t time.Time) (start, end time.Time) {
	u := t.UTC()
	start = time.Date(u.Year(), u.Month(), 1, 0, 0, 0, 0, time.UTC)
	end = start.AddDate(0, 1, 0)
	return start, end
}

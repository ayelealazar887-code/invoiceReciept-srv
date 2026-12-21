package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"document-srv/internal/adapter/postgres/sqlcgen"
	"document-srv/internal/domain"
	"document-srv/internal/service"
)

// DocumentRepo implements both service.DocumentRepository and service.UsageRepository.
type DocumentRepo struct {
	pool *pgxpool.Pool
}

func NewDocumentRepo(pool *pgxpool.Pool) *DocumentRepo {
	return &DocumentRepo{pool: pool}
}

func (r *DocumentRepo) Create(ctx context.Context, doc *domain.Document) error {
	docUUID, err := parseUUID(doc.ID)
	if err != nil {
		return err
	}
	orgUUID, err := parseUUID(doc.OrganizationID)
	if err != nil {
		return err
	}
	flagsJSON, err := marshalFlags(doc.ValidationFlags)
	if err != nil {
		return err
	}
	q := queriesFromContext(ctx, r.pool)
	return q.CreateDocument(ctx, sqlcgen.CreateDocumentParams{
		ID:               docUUID,
		OrganizationID:   orgUUID,
		Status:           string(doc.Status),
		Kind:             string(doc.Kind),
		OriginalFilename: doc.OriginalFilename,
		ContentType:      doc.ContentType,
		SizeBytes:        doc.SizeBytes,
		Sha256:           doc.SHA256,
		StorageKey:       doc.StorageKey,
		ValidationFlags:  flagsJSON,
		CreatedAt:        doc.CreatedAt,
		UpdatedAt:        doc.UpdatedAt,
	})
}

func (r *DocumentRepo) GetByID(ctx context.Context, orgID, docID domain.ID) (*domain.Document, error) {
	orgUUID, err := parseUUID(orgID)
	if err != nil {
		return nil, err
	}
	docUUID, err := parseUUID(docID)
	if err != nil {
		return nil, err
	}
	q := queriesFromContext(ctx, r.pool)
	row, err := q.GetDocumentByID(ctx, sqlcgen.GetDocumentByIDParams{
		OrganizationID: orgUUID,
		ID:             docUUID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, err
	}
	doc, err := toDomainDocument(row)
	if err != nil {
		return nil, err
	}
	items, err := q.ListLineItemsByDocument(ctx, sqlcgen.ListLineItemsByDocumentParams{
		OrganizationID: orgUUID,
		DocumentID:     docUUID,
	})
	if err != nil {
		return nil, err
	}
	doc.LineItems = toDomainLineItems(items)
	return doc, nil
}

func (r *DocumentRepo) List(ctx context.Context, orgID domain.ID, filter service.ListFilter) ([]*domain.Document, error) {
	orgUUID, err := parseUUID(orgID)
	if err != nil {
		return nil, err
	}
	var statusParam pgtype.Text
	if filter.Status != nil {
		statusParam = pgtype.Text{String: string(*filter.Status), Valid: true}
	}
	q := queriesFromContext(ctx, r.pool)
	rows, err := q.ListDocuments(ctx, sqlcgen.ListDocumentsParams{
		OrganizationID: orgUUID,
		Limit:          int32(filter.Limit),
		Offset:         int32(filter.Offset),
		Status:         statusParam,
	})
	if err != nil {
		return nil, err
	}
	return r.hydrateDocuments(ctx, q, orgUUID, rows)
}

func (r *DocumentRepo) UpdateStatus(
	ctx context.Context,
	orgID, docID domain.ID,
	from []domain.DocumentStatus,
	to domain.DocumentStatus,
	failureReason *string,
	attemptCount int,
) error {
	orgUUID, err := parseUUID(orgID)
	if err != nil {
		return err
	}
	docUUID, err := parseUUID(docID)
	if err != nil {
		return err
	}
	fromStrings := make([]string, len(from))
	for i, s := range from {
		fromStrings[i] = string(s)
	}
	q := queriesFromContext(ctx, r.pool)
	affected, err := q.UpdateDocumentStatus(ctx, sqlcgen.UpdateDocumentStatusParams{
		OrganizationID: orgUUID,
		ID:             docUUID,
		Status:         string(to),
		FailureReason:  toPGText(failureReason),
		AttemptCount:   int32(attemptCount),
		UpdatedAt:      time.Now().UTC(),
		Column7:        fromStrings,
	})
	if err != nil {
		return err
	}
	if affected == 0 {
		return domain.ErrInvalidTransition
	}
	return nil
}

func (r *DocumentRepo) SaveExtraction(ctx context.Context, doc *domain.Document) error {
	orgUUID, err := parseUUID(doc.OrganizationID)
	if err != nil {
		return err
	}
	docUUID, err := parseUUID(doc.ID)
	if err != nil {
		return err
	}
	flagsJSON, err := marshalFlags(doc.ValidationFlags)
	if err != nil {
		return err
	}
	q := queriesFromContext(ctx, r.pool)
	affected, err := q.SaveDocumentExtraction(ctx, sqlcgen.SaveDocumentExtractionParams{
		OrganizationID:  orgUUID,
		ID:              docUUID,
		Kind:            string(doc.Kind),
		Currency:        toPGText(doc.Currency),
		VendorName:      toPGText(doc.VendorName),
		VendorTaxID:     toPGText(doc.VendorTaxID),
		InvoiceNumber:   toPGText(doc.InvoiceNumber),
		IssueDate:       doc.IssueDate,
		DueDate:         doc.DueDate,
		SubtotalMinor:   toPGInt8(doc.SubtotalMinor),
		TaxMinor:        toPGInt8(doc.TaxMinor),
		DiscountMinor:   toPGInt8(doc.DiscountMinor),
		TotalMinor:      toPGInt8(doc.TotalMinor),
		ValidationFlags: flagsJSON,
		RawExtraction:   doc.RawExtraction,
		AttemptCount:    int32(doc.AttemptCount),
		UpdatedAt:       doc.UpdatedAt,
	})
	if err != nil {
		return err
	}
	if affected == 0 {
		return domain.ErrInvalidTransition
	}
	return replaceLineItems(ctx, q, orgUUID, docUUID, doc.LineItems)
}

func (r *DocumentRepo) UpdateReview(ctx context.Context, doc *domain.Document) error {
	orgUUID, err := parseUUID(doc.OrganizationID)
	if err != nil {
		return err
	}
	docUUID, err := parseUUID(doc.ID)
	if err != nil {
		return err
	}
	flagsJSON, err := marshalFlags(doc.ValidationFlags)
	if err != nil {
		return err
	}

	execFn := func(txCtx context.Context) error {
		q := queriesFromContext(txCtx, r.pool)
		affected, err := q.UpdateDocumentReview(txCtx, sqlcgen.UpdateDocumentReviewParams{
			OrganizationID:  orgUUID,
			ID:              docUUID,
			Status:          string(doc.Status),
			Kind:            string(doc.Kind),
			Currency:        toPGText(doc.Currency),
			VendorName:      toPGText(doc.VendorName),
			VendorTaxID:     toPGText(doc.VendorTaxID),
			InvoiceNumber:   toPGText(doc.InvoiceNumber),
			IssueDate:       doc.IssueDate,
			DueDate:         doc.DueDate,
			SubtotalMinor:   toPGInt8(doc.SubtotalMinor),
			TaxMinor:        toPGInt8(doc.TaxMinor),
			DiscountMinor:   toPGInt8(doc.DiscountMinor),
			TotalMinor:      toPGInt8(doc.TotalMinor),
			ValidationFlags: flagsJSON,
			ReviewedBy:      toPGText(doc.ReviewedBy),
			ReviewedAt:      doc.ReviewedAt,
			ApprovedAt:      doc.ApprovedAt,
			UpdatedAt:       doc.UpdatedAt,
		})
		if err != nil {
			return err
		}
		if affected == 0 {
			return domain.ErrInvalidTransition
		}
		return replaceLineItems(txCtx, q, orgUUID, docUUID, doc.LineItems)
	}

	return NewTxManager(r.pool).WithinTx(ctx, execFn)
}

func (r *DocumentRepo) ListForExport(ctx context.Context, orgID domain.ID, filter service.ExportFilter) ([]*domain.Document, error) {
	orgUUID, err := parseUUID(orgID)
	if err != nil {
		return nil, err
	}
	var statusParam pgtype.Text
	if filter.Status != nil {
		statusParam = pgtype.Text{String: string(*filter.Status), Valid: true}
	}
	docUUIDs := make([]uuid.UUID, 0, len(filter.DocumentIDs))
	for _, id := range filter.DocumentIDs {
		u, err := parseUUID(id)
		if err != nil {
			return nil, err
		}
		docUUIDs = append(docUUIDs, u)
	}
	q := queriesFromContext(ctx, r.pool)
	rows, err := q.ListDocumentsForExport(ctx, sqlcgen.ListDocumentsForExportParams{
		OrganizationID: orgUUID,
		Column2:        docUUIDs,
		Status:         statusParam,
	})
	if err != nil {
		return nil, err
	}
	return r.hydrateDocuments(ctx, q, orgUUID, rows)
}

func (r *DocumentRepo) Record(ctx context.Context, rec *domain.UsageRecord) error {
	id, err := parseUUID(rec.ID)
	if err != nil {
		return err
	}
	orgUUID, err := parseUUID(rec.OrganizationID)
	if err != nil {
		return err
	}
	docUUID, err := parseUUID(rec.DocumentID)
	if err != nil {
		return err
	}
	q := queriesFromContext(ctx, r.pool)
	return q.RecordUsage(ctx, sqlcgen.RecordUsageParams{
		ID:               id,
		OrganizationID:   orgUUID,
		DocumentID:       docUUID,
		IdempotencyKey:   rec.IdempotencyKey,
		Provider:         rec.Provider,
		Model:            rec.Model,
		PromptTokens:     int32(rec.PromptTokens),
		CompletionTokens: int32(rec.CompletionTokens),
		TotalTokens:      int32(rec.TotalTokens),
		CostMicros:       rec.CostMicros,
		CostCurrency:     rec.CostCurrency,
		LatencyMs:        int32(rec.LatencyMs),
		Status:           string(rec.Status),
		ErrorMessage:     toPGText(rec.ErrorMessage),
		CreatedAt:        rec.CreatedAt,
	})
}

func (r *DocumentRepo) TotalsByDocument(ctx context.Context, orgID, docID domain.ID) (domain.UsageTotals, error) {
	orgUUID, err := parseUUID(orgID)
	if err != nil {
		return domain.UsageTotals{}, err
	}
	docUUID, err := parseUUID(docID)
	if err != nil {
		return domain.UsageTotals{}, err
	}
	q := queriesFromContext(ctx, r.pool)
	row, err := q.GetUsageTotalsByDocument(ctx, sqlcgen.GetUsageTotalsByDocumentParams{
		OrganizationID: orgUUID,
		DocumentID:     docUUID,
	})
	if err != nil {
		return domain.UsageTotals{}, err
	}
	return domain.UsageTotals{
		PromptTokens:     int(row.PromptTokens),
		CompletionTokens: int(row.CompletionTokens),
		TotalTokens:      int(row.TotalTokens),
		CostMicros:       row.CostMicros,
		CostCurrency:     row.CostCurrency,
		AttemptCount:     int(row.AttemptCount),
	}, nil
}

func (r *DocumentRepo) MonthlyBudget(ctx context.Context, orgID domain.ID, monthStart, monthEnd time.Time) (service.BudgetStatus, error) {
	orgUUID, err := parseUUID(orgID)
	if err != nil {
		return service.BudgetStatus{}, err
	}
	q := queriesFromContext(ctx, r.pool)
	row, err := q.GetMonthlyBudgetUsage(ctx, sqlcgen.GetMonthlyBudgetUsageParams{
		ID:          orgUUID,
		CreatedAt:   monthStart,
		CreatedAt_2: monthEnd,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return service.BudgetStatus{}, domain.ErrNotFound
		}
		return service.BudgetStatus{}, err
	}
	return service.BudgetStatus{
		BudgetMicros: row.BudgetMicros,
		SpentMicros:  row.SpentMicros,
	}, nil
}

func (r *DocumentRepo) hydrateDocuments(ctx context.Context, q *sqlcgen.Queries, orgUUID uuid.UUID, rows []sqlcgen.Document) ([]*domain.Document, error) {
	docs := make([]*domain.Document, 0, len(rows))
	if len(rows) == 0 {
		return docs, nil
	}
	ids := make([]uuid.UUID, len(rows))
	byID := make(map[uuid.UUID]*domain.Document, len(rows))
	for i, row := range rows {
		d, err := toDomainDocument(row)
		if err != nil {
			return nil, err
		}
		docs = append(docs, d)
		ids[i] = row.ID
		byID[row.ID] = d
	}

	items, err := q.ListLineItemsByDocuments(ctx, sqlcgen.ListLineItemsByDocumentsParams{
		OrganizationID: orgUUID,
		Column2:        ids,
	})
	if err != nil {
		return nil, err
	}
	for _, li := range items {
		if d, ok := byID[li.DocumentID]; ok {
			d.LineItems = append(d.LineItems, toDomainLineItem(li))
		}
	}
	return docs, nil
}

func replaceLineItems(ctx context.Context, q *sqlcgen.Queries, orgUUID, docUUID uuid.UUID, items []domain.LineItem) error {
	if err := q.DeleteLineItemsByDocument(ctx, sqlcgen.DeleteLineItemsByDocumentParams{
		OrganizationID: orgUUID,
		DocumentID:     docUUID,
	}); err != nil {
		return err
	}
	for i, item := range items {
		itemUUID, err := parseUUID(item.ID)
		if err != nil {
			itemUUID = uuid.New()
		}
		qty, err := toPGNumeric(item.Quantity)
		if err != nil {
			return fmt.Errorf("line item %d quantity: %w", i, err)
		}
		if err := q.InsertLineItem(ctx, sqlcgen.InsertLineItemParams{
			ID:             itemUUID,
			OrganizationID: orgUUID,
			DocumentID:     docUUID,
			Position:       int32(i),
			Description:    toPGText(item.Description),
			Quantity:       qty,
			UnitPriceMinor: toPGInt8(item.UnitPriceMinor),
			TaxMinor:       toPGInt8(item.TaxMinor),
			AmountMinor:    toPGInt8(item.AmountMinor),
		}); err != nil {
			return err
		}
	}
	return nil
}

func toDomainDocument(row sqlcgen.Document) (*domain.Document, error) {
	var flags []domain.ValidationFlag
	if len(row.ValidationFlags) > 0 {
		if err := json.Unmarshal(row.ValidationFlags, &flags); err != nil {
			return nil, fmt.Errorf("unmarshal validation_flags: %w", err)
		}
	}
	if flags == nil {
		flags = []domain.ValidationFlag{}
	}
	return &domain.Document{
		ID:               domain.ID(row.ID.String()),
		OrganizationID:   domain.ID(row.OrganizationID.String()),
		Status:           domain.DocumentStatus(row.Status),
		Kind:             domain.DocumentKind(row.Kind),
		OriginalFilename: row.OriginalFilename,
		ContentType:      row.ContentType,
		SizeBytes:        row.SizeBytes,
		SHA256:           row.Sha256,
		StorageKey:       row.StorageKey,
		Currency:         fromPGText(row.Currency),
		VendorName:       fromPGText(row.VendorName),
		VendorTaxID:      fromPGText(row.VendorTaxID),
		InvoiceNumber:    fromPGText(row.InvoiceNumber),
		IssueDate:        row.IssueDate,
		DueDate:          row.DueDate,
		SubtotalMinor:    fromPGInt8(row.SubtotalMinor),
		TaxMinor:         fromPGInt8(row.TaxMinor),
		DiscountMinor:    fromPGInt8(row.DiscountMinor),
		TotalMinor:       fromPGInt8(row.TotalMinor),
		LineItems:        []domain.LineItem{},
		ValidationFlags:  flags,
		RawExtraction:    row.RawExtraction,
		FailureReason:    fromPGText(row.FailureReason),
		AttemptCount:     int(row.AttemptCount),
		ReviewedBy:       fromPGText(row.ReviewedBy),
		ReviewedAt:       row.ReviewedAt,
		ApprovedAt:       row.ApprovedAt,
		CreatedAt:        row.CreatedAt,
		UpdatedAt:        row.UpdatedAt,
	}, nil
}

func toDomainLineItems(rows []sqlcgen.DocumentLineItem) []domain.LineItem {
	items := make([]domain.LineItem, len(rows))
	for i, r := range rows {
		items[i] = toDomainLineItem(r)
	}
	return items
}

func toDomainLineItem(r sqlcgen.DocumentLineItem) domain.LineItem {
	return domain.LineItem{
		ID:             domain.ID(r.ID.String()),
		Position:       int(r.Position),
		Description:    fromPGText(r.Description),
		Quantity:       fromPGNumeric(r.Quantity),
		UnitPriceMinor: fromPGInt8(r.UnitPriceMinor),
		TaxMinor:       fromPGInt8(r.TaxMinor),
		AmountMinor:    fromPGInt8(r.AmountMinor),
	}
}

func marshalFlags(flags []domain.ValidationFlag) ([]byte, error) {
	if flags == nil {
		flags = []domain.ValidationFlag{}
	}
	return json.Marshal(flags)
}

func parseUUID(id domain.ID) (uuid.UUID, error) {
	u, err := uuid.Parse(id.String())
	if err != nil {
		return uuid.Nil, fmt.Errorf("%w: invalid uuid %q", domain.ErrInvalidInput, id)
	}
	return u, nil
}

func toPGText(s *string) pgtype.Text {
	if s == nil {
		return pgtype.Text{Valid: false}
	}
	return pgtype.Text{String: *s, Valid: true}
}

func fromPGText(t pgtype.Text) *string {
	if !t.Valid {
		return nil
	}
	v := t.String
	return &v
}

func toPGInt8(n *int64) pgtype.Int8 {
	if n == nil {
		return pgtype.Int8{Valid: false}
	}
	return pgtype.Int8{Int64: *n, Valid: true}
}

func fromPGInt8(n pgtype.Int8) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}

func toPGNumeric(s *string) (pgtype.Numeric, error) {
	if s == nil {
		return pgtype.Numeric{Valid: false}, nil
	}
	var num pgtype.Numeric
	if err := num.Scan(*s); err != nil {
		return pgtype.Numeric{}, err
	}
	return num, nil
}

func fromPGNumeric(num pgtype.Numeric) *string {
	if !num.Valid {
		return nil
	}
	val, err := num.Value()
	if err != nil || val == nil {
		return nil
	}
	s := fmt.Sprint(val)
	return &s
}

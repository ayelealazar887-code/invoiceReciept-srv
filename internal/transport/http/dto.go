package http

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"document-srv/internal/domain"
	"document-srv/internal/service"
)

type errorResponse struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, errorResponse{Code: code, Message: msg})
}

func writeDomainError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrMissingOrgID):
		writeError(w, http.StatusUnauthorized, "MISSING_ORG_ID", err.Error())
	case errors.Is(err, domain.ErrNotFound):
		writeError(w, http.StatusNotFound, "NOT_FOUND", err.Error())
	case errors.Is(err, domain.ErrFileTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "FILE_TOO_LARGE", err.Error())
	case errors.Is(err, domain.ErrUnsupportedType):
		writeError(w, http.StatusUnsupportedMediaType, "UNSUPPORTED_FILE_TYPE", err.Error())
	case errors.Is(err, domain.ErrUnresolvedErrors):
		writeError(w, http.StatusConflict, "UNRESOLVED_VALIDATION_ERRORS", err.Error())
	case errors.Is(err, domain.ErrInvalidTransition):
		writeError(w, http.StatusConflict, "INVALID_TRANSITION", err.Error())
	case errors.Is(err, domain.ErrConflict):
		writeError(w, http.StatusConflict, "CONFLICT", err.Error())
	case errors.Is(err, domain.ErrInvalidInput):
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
	}
}

type lineItemDTO struct {
	ID             string  `json:"id,omitempty"`
	Position       int     `json:"position"`
	Description    *string `json:"description"`
	Quantity       *string `json:"quantity"`
	UnitPriceMinor *int64  `json:"unit_price_minor"`
	TaxMinor       *int64  `json:"tax_minor"`
	AmountMinor    *int64  `json:"amount_minor"`
}

type usageDTO struct {
	PromptTokens     int    `json:"prompt_tokens"`
	CompletionTokens int    `json:"completion_tokens"`
	TotalTokens      int    `json:"total_tokens"`
	CostMicros       int64  `json:"cost_micros"`
	CostCurrency     string `json:"cost_currency"`
	AttemptCount     int    `json:"attempt_count"`
}

type documentDTO struct {
	ID               string                  `json:"id"`
	OrganizationID   string                  `json:"organization_id"`
	Status           string                  `json:"status"`
	Kind             string                  `json:"kind"`
	OriginalFilename string                  `json:"original_filename"`
	ContentType      string                  `json:"content_type"`
	SizeBytes        int64                   `json:"size_bytes"`
	Currency         *string                 `json:"currency"`
	VendorName       *string                 `json:"vendor_name"`
	VendorTaxID      *string                 `json:"vendor_tax_id"`
	InvoiceNumber    *string                 `json:"invoice_number"`
	IssueDate        *string                 `json:"issue_date"`
	DueDate          *string                 `json:"due_date"`
	SubtotalMinor    *int64                  `json:"subtotal_minor"`
	TaxMinor         *int64                  `json:"tax_minor"`
	DiscountMinor    *int64                  `json:"discount_minor"`
	TotalMinor       *int64                  `json:"total_minor"`
	LineItems        []lineItemDTO           `json:"line_items"`
	ValidationFlags  []domain.ValidationFlag `json:"validation_flags"`
	FailureReason    *string                 `json:"failure_reason"`
	AttemptCount     int                     `json:"attempt_count"`
	ReviewedBy       *string                 `json:"reviewed_by"`
	ReviewedAt       *time.Time              `json:"reviewed_at"`
	ApprovedAt       *time.Time              `json:"approved_at"`
	CreatedAt        time.Time               `json:"created_at"`
	UpdatedAt        time.Time               `json:"updated_at"`
	Usage            *usageDTO               `json:"usage,omitempty"`
}

func toDocumentDTO(doc *domain.Document, usage *domain.UsageTotals) documentDTO {
	items := make([]lineItemDTO, len(doc.LineItems))
	for i, li := range doc.LineItems {
		items[i] = lineItemDTO{
			ID:             li.ID.String(),
			Position:       li.Position,
			Description:    li.Description,
			Quantity:       li.Quantity,
			UnitPriceMinor: li.UnitPriceMinor,
			TaxMinor:       li.TaxMinor,
			AmountMinor:    li.AmountMinor,
		}
	}
	flags := doc.ValidationFlags
	if flags == nil {
		flags = []domain.ValidationFlag{}
	}
	dto := documentDTO{
		ID:               doc.ID.String(),
		OrganizationID:   doc.OrganizationID.String(),
		Status:           string(doc.Status),
		Kind:             string(doc.Kind),
		OriginalFilename: doc.OriginalFilename,
		ContentType:      doc.ContentType,
		SizeBytes:        doc.SizeBytes,
		Currency:         doc.Currency,
		VendorName:       doc.VendorName,
		VendorTaxID:      doc.VendorTaxID,
		InvoiceNumber:    doc.InvoiceNumber,
		IssueDate:        formatDatePtr(doc.IssueDate),
		DueDate:          formatDatePtr(doc.DueDate),
		SubtotalMinor:    doc.SubtotalMinor,
		TaxMinor:         doc.TaxMinor,
		DiscountMinor:    doc.DiscountMinor,
		TotalMinor:       doc.TotalMinor,
		LineItems:        items,
		ValidationFlags:  flags,
		FailureReason:    doc.FailureReason,
		AttemptCount:     doc.AttemptCount,
		ReviewedBy:       doc.ReviewedBy,
		ReviewedAt:       doc.ReviewedAt,
		ApprovedAt:       doc.ApprovedAt,
		CreatedAt:        doc.CreatedAt,
		UpdatedAt:        doc.UpdatedAt,
	}
	if usage != nil {
		dto.Usage = &usageDTO{
			PromptTokens:     usage.PromptTokens,
			CompletionTokens: usage.CompletionTokens,
			TotalTokens:      usage.TotalTokens,
			CostMicros:       usage.CostMicros,
			CostCurrency:     usage.CostCurrency,
			AttemptCount:     usage.AttemptCount,
		}
	}
	return dto
}

type updateDocumentRequest struct {
	Kind          string        `json:"kind"`
	Currency      *string       `json:"currency"`
	VendorName    *string       `json:"vendor_name"`
	VendorTaxID   *string       `json:"vendor_tax_id"`
	InvoiceNumber *string       `json:"invoice_number"`
	IssueDate     *string       `json:"issue_date"`
	DueDate       *string       `json:"due_date"`
	SubtotalMinor *int64        `json:"subtotal_minor"`
	TaxMinor      *int64        `json:"tax_minor"`
	DiscountMinor *int64        `json:"discount_minor"`
	TotalMinor    *int64        `json:"total_minor"`
	LineItems     []lineItemDTO `json:"line_items"`
}

func (r updateDocumentRequest) toExtractedFields() (domain.ExtractedFields, error) {
	issueDate, err := parseDatePtr(r.IssueDate)
	if err != nil {
		return domain.ExtractedFields{}, fmt.Errorf("%w: issue_date must be YYYY-MM-DD", domain.ErrInvalidInput)
	}
	dueDate, err := parseDatePtr(r.DueDate)
	if err != nil {
		return domain.ExtractedFields{}, fmt.Errorf("%w: due_date must be YYYY-MM-DD", domain.ErrInvalidInput)
	}
	items := make([]domain.LineItem, len(r.LineItems))
	for i, li := range r.LineItems {
		items[i] = domain.LineItem{
			ID:             domain.ID(li.ID),
			Position:       i,
			Description:    li.Description,
			Quantity:       li.Quantity,
			UnitPriceMinor: li.UnitPriceMinor,
			TaxMinor:       li.TaxMinor,
			AmountMinor:    li.AmountMinor,
		}
	}
	kind := domain.DocumentKind(r.Kind)
	if kind == "" {
		kind = domain.KindUnknown
	}
	return domain.ExtractedFields{
		Kind:          kind,
		Currency:      r.Currency,
		VendorName:    r.VendorName,
		VendorTaxID:   r.VendorTaxID,
		InvoiceNumber: r.InvoiceNumber,
		IssueDate:     issueDate,
		DueDate:       dueDate,
		SubtotalMinor: r.SubtotalMinor,
		TaxMinor:      r.TaxMinor,
		DiscountMinor: r.DiscountMinor,
		TotalMinor:    r.TotalMinor,
		LineItems:     items,
	}, nil
}

type approveDocumentRequest struct {
	AcknowledgeWarnings bool `json:"acknowledge_warnings"`
}

func formatDatePtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format("2006-01-02")
	return &s
}

func parseDatePtr(s *string) (*time.Time, error) {
	if s == nil || *s == "" {
		return nil, nil
	}
	t, err := time.Parse("2006-01-02", *s)
	if err != nil {
		return nil, err
	}
	u := t.UTC()
	return &u, nil
}

func decodeExportFormat(raw string) service.ExportFormat {
	if raw == "" {
		return service.ExportFormatCSV
	}
	return service.ExportFormat(raw)
}

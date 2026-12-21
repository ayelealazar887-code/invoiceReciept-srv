package domain

import (
	"fmt"
	"strings"
	"time"
)

type DocumentStatus string

const (
	StatusPending     DocumentStatus = "pending"
	StatusProcessing  DocumentStatus = "processing"
	StatusNeedsReview DocumentStatus = "needs_review"
	StatusApproved    DocumentStatus = "approved"
	StatusFailed      DocumentStatus = "failed"
)

func (s DocumentStatus) IsValid() bool {
	switch s {
	case StatusPending, StatusProcessing, StatusNeedsReview, StatusApproved, StatusFailed:
		return true
	default:
		return false
	}
}

func (s DocumentStatus) CanTransitionTo(next DocumentStatus) bool {
	switch s {
	case StatusPending:
		return next == StatusProcessing || next == StatusFailed
	case StatusProcessing:
		return next == StatusNeedsReview || next == StatusFailed || next == StatusPending
	case StatusNeedsReview:
		return next == StatusApproved || next == StatusNeedsReview
	case StatusApproved:
		return false
	case StatusFailed:
		return next == StatusPending
	default:
		return false
	}
}

type DocumentKind string

const (
	KindInvoice DocumentKind = "invoice"
	KindReceipt DocumentKind = "receipt"
	KindUnknown DocumentKind = "unknown"
)

func (k DocumentKind) IsValid() bool {
	switch k {
	case KindInvoice, KindReceipt, KindUnknown:
		return true
	default:
		return false
	}
}

// LineItem represents an extracted or user-edited document line item.
// Missing fields stay nil — never guessed.
type LineItem struct {
	ID             ID
	Position       int
	Description    *string
	Quantity       *string // Exact decimal string (e.g. "2.5"), never float
	UnitPriceMinor *int64
	TaxMinor       *int64
	AmountMinor    *int64
}

// ExtractedFields holds the structured output produced by an LLM extractor or review update.
// Missing fields remain nil.
type ExtractedFields struct {
	Kind          DocumentKind
	Currency      *string
	VendorName    *string
	VendorTaxID   *string
	InvoiceNumber *string
	IssueDate     *time.Time
	DueDate       *time.Time
	SubtotalMinor *int64
	TaxMinor      *int64
	DiscountMinor *int64
	TotalMinor    *int64
	LineItems     []LineItem
}

// Document is the aggregate root representing an uploaded invoice or receipt.
type Document struct {
	ID               ID
	OrganizationID   ID
	Status           DocumentStatus
	Kind             DocumentKind
	OriginalFilename string
	ContentType      string
	SizeBytes        int64
	SHA256           string
	StorageKey       string

	Currency      *string
	VendorName    *string
	VendorTaxID   *string
	InvoiceNumber *string
	IssueDate     *time.Time
	DueDate       *time.Time
	SubtotalMinor *int64
	TaxMinor      *int64
	DiscountMinor *int64
	TotalMinor    *int64
	LineItems     []LineItem

	ValidationFlags []ValidationFlag
	RawExtraction   []byte
	FailureReason   *string
	AttemptCount    int
	ReviewedBy      *string
	ReviewedAt      *time.Time
	ApprovedAt      *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// ApplyFields copies extracted or edited fields onto the document and re-runs validation.
func (d *Document) ApplyFields(f ExtractedFields) {
	if f.Kind.IsValid() {
		d.Kind = f.Kind
	} else {
		d.Kind = KindUnknown
	}
	d.Currency = trimPtr(f.Currency)
	if d.Currency != nil {
		upper := strings.ToUpper(*d.Currency)
		d.Currency = &upper
	}
	d.VendorName = trimPtr(f.VendorName)
	d.VendorTaxID = trimPtr(f.VendorTaxID)
	d.InvoiceNumber = trimPtr(f.InvoiceNumber)
	d.IssueDate = normalizeDatePtr(f.IssueDate)
	d.DueDate = normalizeDatePtr(f.DueDate)
	d.SubtotalMinor = f.SubtotalMinor
	d.TaxMinor = f.TaxMinor
	d.DiscountMinor = f.DiscountMinor
	d.TotalMinor = f.TotalMinor

	items := make([]LineItem, len(f.LineItems))
	for i, item := range f.LineItems {
		item.Position = i
		item.Description = trimPtr(item.Description)
		item.Quantity = trimPtr(item.Quantity)
		items[i] = item
	}
	d.LineItems = items
	d.ValidationFlags = ValidateDocument(d)
}

// Transition validates and updates the document status.
func (d *Document) Transition(next DocumentStatus) error {
	if !d.Status.CanTransitionTo(next) {
		return fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, d.Status, next)
	}
	d.Status = next
	return nil
}

// HasBlockingFlags reports whether any validation flag has error severity.
func (d *Document) HasBlockingFlags() bool {
	for _, flag := range d.ValidationFlags {
		if flag.Severity == SeverityError {
			return true
		}
	}
	return false
}

// Approve transitions a reviewed document to approved.
// If error-severity validation flags exist, acknowledgeWarnings must be true.
func (d *Document) Approve(reviewer string, now time.Time, acknowledgeWarnings bool) error {
	if d.Status != StatusNeedsReview {
		return fmt.Errorf("%w: cannot approve document in status %s", ErrInvalidTransition, d.Status)
	}
	d.ValidationFlags = ValidateDocument(d)
	if d.HasBlockingFlags() && !acknowledgeWarnings {
		return ErrUnresolvedErrors
	}
	d.Status = StatusApproved
	rev := strings.TrimSpace(reviewer)
	if rev != "" {
		d.ReviewedBy = &rev
	}
	ts := now.UTC()
	d.ReviewedAt = &ts
	d.ApprovedAt = &ts
	d.UpdatedAt = ts
	return nil
}

func trimPtr(s *string) *string {
	if s == nil {
		return nil
	}
	v := strings.TrimSpace(*s)
	if v == "" {
		return nil
	}
	return &v
}

func normalizeDatePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	return &u
}

package domain

import (
	"errors"
	"testing"
	"time"
)

func strPtr(s string) *string    { return &s }
func i64Ptr(v int64) *int64      { return &v }
func datePtr(s string) *time.Time { t, _ := time.Parse("2006-01-02", s); return &t }

func TestMoneyArithmeticAndFormatting(t *testing.T) {
	usd1, err := NewMoney(1250, "usd")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	usd2, _ := NewMoney(375, "USD")
	sum, err := usd1.Add(usd2)
	if err != nil || sum.AmountMinor != 1625 || sum.Currency != "USD" {
		t.Fatalf("got (%+v, %v), want 1625 USD", sum, err)
	}
	eur, _ := NewMoney(100, "EUR")
	if _, err := usd1.Add(eur); !errors.Is(err, ErrCurrencyMismatch) {
		t.Fatalf("expected ErrCurrencyMismatch, got %v", err)
	}
	if got := FormatMinor(1625, 2); got != "16.25" {
		t.Fatalf("FormatMinor(1625, 2) = %q, want 16.25", got)
	}
	if got := FormatMinor(-50, 2); got != "-0.50" {
		t.Fatalf("FormatMinor(-50, 2) = %q, want -0.50", got)
	}
	if got := FormatMinor(1200, 0); got != "1200" {
		t.Fatalf("FormatMinor(1200, 0) = %q, want 1200", got)
	}
	if got := FormatMinor(1234, 3); got != "1.234" {
		t.Fatalf("FormatMinor(1234, 3) = %q, want 1.234", got)
	}
}

func TestValidateDocumentBalanced(t *testing.T) {
	doc := &Document{Status: StatusNeedsReview}
	doc.ApplyFields(ExtractedFields{
		Kind:          KindInvoice,
		Currency:      strPtr("USD"),
		VendorName:    strPtr("Acme Corp"),
		InvoiceNumber: strPtr("INV-1"),
		IssueDate:     datePtr("2026-12-01"),
		DueDate:       datePtr("2026-12-31"),
		SubtotalMinor: i64Ptr(833), // 2.5 * 333 = 832.5 -> rounds half-up to 833
		TaxMinor:      i64Ptr(100),
		DiscountMinor: i64Ptr(33),
		TotalMinor:    i64Ptr(900),
		LineItems: []LineItem{
			{
				Description:    strPtr("Consulting"),
				Quantity:       strPtr("2.5"),
				UnitPriceMinor: i64Ptr(333),
				TaxMinor:       i64Ptr(100),
				AmountMinor:    i64Ptr(833),
			},
		},
	})
	if len(doc.ValidationFlags) != 0 {
		t.Fatalf("expected no flags, got %+v", doc.ValidationFlags)
	}
}

func TestValidateDocumentDetectsMismatches(t *testing.T) {
	doc := &Document{Status: StatusNeedsReview}
	doc.ApplyFields(ExtractedFields{
		Kind:          KindReceipt,
		Currency:      strPtr("EUR"),
		VendorName:    strPtr("Coffee Shop"),
		IssueDate:     datePtr("2026-12-10"),
		DueDate:       datePtr("2026-12-01"), // before issue date
		SubtotalMinor: i64Ptr(1000),
		TaxMinor:      i64Ptr(200),
		TotalMinor:    i64Ptr(1300), // wrong: should be 1200
		LineItems: []LineItem{
			{
				Description:    strPtr("Latte"),
				Quantity:       strPtr("2"),
				UnitPriceMinor: i64Ptr(400), // 2*400=800 != 900
				TaxMinor:       i64Ptr(150), // 150 != 200
				AmountMinor:    i64Ptr(900), // 900 != 1000
			},
		},
	})

	codes := make(map[string]bool)
	for _, f := range doc.ValidationFlags {
		codes[f.Code] = true
	}
	for _, want := range []string{
		"INVALID_DATE_RANGE",
		"LINE_AMOUNT_MISMATCH",
		"SUBTOTAL_MISMATCH",
		"TAX_SUM_MISMATCH",
		"TOTAL_MISMATCH",
	} {
		if !codes[want] {
			t.Errorf("expected flag %s, got flags: %+v", want, doc.ValidationFlags)
		}
	}

	if err := doc.Approve("alice", time.Now(), false); !errors.Is(err, ErrUnresolvedErrors) {
		t.Fatalf("expected ErrUnresolvedErrors without ack, got %v", err)
	}
	if err := doc.Approve("alice", time.Now(), true); err != nil {
		t.Fatalf("expected approve with ack to succeed, got %v", err)
	}
	if doc.Status != StatusApproved {
		t.Fatalf("status = %s, want approved", doc.Status)
	}
}

func TestValidateUploadMagicBytes(t *testing.T) {
	pdf := []byte("%PDF-1.4 sample")
	ct, err := ValidateUpload("invoice.pdf", int64(len(pdf)), pdf)
	if err != nil || ct != "application/pdf" {
		t.Fatalf("got (%q, %v), want application/pdf", ct, err)
	}

	png := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00}
	ct, err = ValidateUpload("receipt.png", int64(len(png)), png)
	if err != nil || ct != "image/png" {
		t.Fatalf("got (%q, %v), want image/png", ct, err)
	}

	// Spoofed extension with plain text must fail.
	text := []byte("not really a pdf")
	if _, err := ValidateUpload("invoice.pdf", int64(len(text)), text); !errors.Is(err, ErrUnsupportedType) {
		t.Fatalf("expected ErrUnsupportedType, got %v", err)
	}

	if _, err := ValidateUpload("big.pdf", MaxUploadSizeBytes+1, pdf); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("expected ErrFileTooLarge, got %v", err)
	}
}

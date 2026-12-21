package export

import (
	"bytes"
	"context"
	"encoding/csv"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"

	"document-srv/internal/domain"
)

func sPtr(s string) *string   { return &s }
func i64Ptr(v int64) *int64  { return &v }

func sampleDoc() *domain.Document {
	issue := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	approved := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	return &domain.Document{
		ID:             "doc-1",
		OrganizationID: "org-1",
		Status:         domain.StatusApproved,
		Kind:           domain.KindInvoice,
		Currency:       sPtr("USD"),
		VendorName:     sPtr("=EVIL() Vendor"), // tests CSV formula neutralization
		InvoiceNumber:  sPtr("INV-100"),
		IssueDate:      &issue,
		SubtotalMinor:  i64Ptr(10000),
		TaxMinor:       i64Ptr(800),
		DiscountMinor:  i64Ptr(0),
		TotalMinor:     i64Ptr(10800),
		ReviewedBy:     sPtr("reviewer-1"),
		ApprovedAt:     &approved,
		LineItems: []domain.LineItem{
			{
				Position:       0,
				Description:    sPtr("Widget"),
				Quantity:       sPtr("2"),
				UnitPriceMinor: i64Ptr(5000),
				TaxMinor:       i64Ptr(800),
				AmountMinor:    i64Ptr(10000),
			},
		},
	}
}

func TestCSVExporter(t *testing.T) {
	var buf bytes.Buffer
	exp := NewCSVExporter()
	if err := exp.Write(context.Background(), []*domain.Document{sampleDoc()}, &buf); err != nil {
		t.Fatalf("write csv: %v", err)
	}
	rows, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatalf("parse csv: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected 2 rows (header+data), got %d", len(rows))
	}
	if rows[1][3] != "'=EVIL() Vendor" {
		t.Fatalf("expected neutralized vendor_name, got %q", rows[1][3])
	}
	if rows[1][12] != "108.00" || rows[1][16] != "10800" {
		t.Fatalf("unexpected total columns: %q / %q", rows[1][12], rows[1][16])
	}
}

func TestXLSXExporter(t *testing.T) {
	var buf bytes.Buffer
	exp := NewXLSXExporter()
	if err := exp.Write(context.Background(), []*domain.Document{sampleDoc()}, &buf); err != nil {
		t.Fatalf("write xlsx: %v", err)
	}
	f, err := excelize.OpenReader(&buf)
	if err != nil {
		t.Fatalf("open xlsx: %v", err)
	}
	defer func() { _ = f.Close() }()

	docRows, err := f.GetRows("Documents")
	if err != nil || len(docRows) != 2 {
		t.Fatalf("expected 2 rows in Documents sheet, got %d (err=%v)", len(docRows), err)
	}
	if docRows[1][12] != "108.00" {
		t.Fatalf("expected 108.00 in total column, got %q", docRows[1][12])
	}
	lineRows, err := f.GetRows("Line Items")
	if err != nil || len(lineRows) != 2 {
		t.Fatalf("expected 2 rows in Line Items sheet, got %d (err=%v)", len(lineRows), err)
	}
	if lineRows[1][3] != "Widget" || lineRows[1][7] != "10000" {
		t.Fatalf("unexpected line item row: %+v", lineRows[1])
	}
}

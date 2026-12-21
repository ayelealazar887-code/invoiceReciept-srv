package export

import (
	"context"
	"encoding/csv"
	"io"
	"strconv"
	"strings"
	"time"

	"document-srv/internal/domain"
	"document-srv/internal/service"
)

var spreadsheetHeaders = []string{
	"document_id",
	"kind",
	"status",
	"vendor_name",
	"vendor_tax_id",
	"invoice_number",
	"issue_date",
	"due_date",
	"currency",
	"subtotal",
	"tax",
	"discount",
	"total",
	"subtotal_minor",
	"tax_minor",
	"discount_minor",
	"total_minor",
	"line_item_count",
	"validation_flags",
	"reviewed_by",
	"approved_at",
}

// CSVExporter renders approved documents to RFC-4180 CSV with integer minor units
// and exact formatted decimal strings (no floats).
type CSVExporter struct{}

func NewCSVExporter() *CSVExporter { return &CSVExporter{} }

func (e *CSVExporter) Format() service.ExportFormat { return service.ExportFormatCSV }
func (e *CSVExporter) ContentType() string          { return "text/csv; charset=utf-8" }
func (e *CSVExporter) FileExtension() string        { return "csv" }

func (e *CSVExporter) Write(ctx context.Context, docs []*domain.Document, w io.Writer) error {
	cw := csv.NewWriter(w)
	if err := cw.Write(spreadsheetHeaders); err != nil {
		return err
	}
	for _, doc := range docs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := cw.Write(documentRow(doc)); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

func documentRow(doc *domain.Document) []string {
	decimals := 2
	if doc.Currency != nil {
		decimals = domain.CurrencyDecimals(*doc.Currency)
	}
	flagCodes := make([]string, 0, len(doc.ValidationFlags))
	for _, f := range doc.ValidationFlags {
		flagCodes = append(flagCodes, f.Code)
	}

	return []string{
		doc.ID.String(),
		string(doc.Kind),
		string(doc.Status),
		csvSafe(strPtr(doc.VendorName)),
		csvSafe(strPtr(doc.VendorTaxID)),
		csvSafe(strPtr(doc.InvoiceNumber)),
		datePtr(doc.IssueDate),
		datePtr(doc.DueDate),
		strPtr(doc.Currency),
		fmtMoneyPtr(doc.SubtotalMinor, decimals),
		fmtMoneyPtr(doc.TaxMinor, decimals),
		fmtMoneyPtr(doc.DiscountMinor, decimals),
		fmtMoneyPtr(doc.TotalMinor, decimals),
		intPtr(doc.SubtotalMinor),
		intPtr(doc.TaxMinor),
		intPtr(doc.DiscountMinor),
		intPtr(doc.TotalMinor),
		strconv.Itoa(len(doc.LineItems)),
		strings.Join(flagCodes, ";"),
		csvSafe(strPtr(doc.ReviewedBy)),
		tsPtr(doc.ApprovedAt),
	}
}

// csvSafe neutralizes spreadsheet formula injection for untrusted extracted strings.
func csvSafe(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	default:
		return s
	}
}

func strPtr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func intPtr(p *int64) string {
	if p == nil {
		return ""
	}
	return strconv.FormatInt(*p, 10)
}

func fmtMoneyPtr(p *int64, decimals int) string {
	if p == nil {
		return ""
	}
	return domain.FormatMinor(*p, decimals)
}

func datePtr(p *time.Time) string {
	if p == nil {
		return ""
	}
	return p.UTC().Format("2006-01-02")
}

func tsPtr(p *time.Time) string {
	if p == nil {
		return ""
	}
	return p.UTC().Format(time.RFC3339)
}

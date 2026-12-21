package export

import (
	"context"
	"fmt"
	"io"

	"github.com/xuri/excelize/v2"

	"document-srv/internal/domain"
	"document-srv/internal/service"
)

// XLSXExporter renders approved documents into a two-sheet Excel workbook:
// "Documents" (summary) and "Line Items".
type XLSXExporter struct{}

func NewXLSXExporter() *XLSXExporter { return &XLSXExporter{} }

func (e *XLSXExporter) Format() service.ExportFormat { return service.ExportFormatXLSX }
func (e *XLSXExporter) ContentType() string {
	return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
}
func (e *XLSXExporter) FileExtension() string { return "xlsx" }

func (e *XLSXExporter) Write(ctx context.Context, docs []*domain.Document, w io.Writer) error {
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()

	const docSheet = "Documents"
	const lineSheet = "Line Items"

	defaultSheet := f.GetSheetName(0)
	if err := f.SetSheetName(defaultSheet, docSheet); err != nil {
		return fmt.Errorf("rename sheet: %w", err)
	}
	if _, err := f.NewSheet(lineSheet); err != nil {
		return fmt.Errorf("create line items sheet: %w", err)
	}

	// Write Documents header
	for colIdx, h := range spreadsheetHeaders {
		cell, err := excelize.CoordinatesToCellName(colIdx+1, 1)
		if err != nil {
			return err
		}
		if err := f.SetCellValue(docSheet, cell, h); err != nil {
			return err
		}
	}

	lineHeaders := []string{
		"document_id",
		"invoice_number",
		"position",
		"description",
		"quantity",
		"unit_price_minor",
		"tax_minor",
		"amount_minor",
		"currency",
	}
	for colIdx, h := range lineHeaders {
		cell, err := excelize.CoordinatesToCellName(colIdx+1, 1)
		if err != nil {
			return err
		}
		if err := f.SetCellValue(lineSheet, cell, h); err != nil {
			return err
		}
	}

	lineRowNum := 2
	for rowIdx, doc := range docs {
		if err := ctx.Err(); err != nil {
			return err
		}
		row := documentRow(doc)
		for colIdx, val := range row {
			cell, err := excelize.CoordinatesToCellName(colIdx+1, rowIdx+2)
			if err != nil {
				return err
			}
			if err := f.SetCellValue(docSheet, cell, val); err != nil {
				return err
			}
		}

		for _, item := range doc.LineItems {
			vals := []any{
				doc.ID.String(),
				csvSafe(strPtr(doc.InvoiceNumber)),
				item.Position,
				csvSafe(strPtr(item.Description)),
				strPtr(item.Quantity),
				intPtr(item.UnitPriceMinor),
				intPtr(item.TaxMinor),
				intPtr(item.AmountMinor),
				strPtr(doc.Currency),
			}
			for colIdx, val := range vals {
				cell, err := excelize.CoordinatesToCellName(colIdx+1, lineRowNum)
				if err != nil {
					return err
				}
				if err := f.SetCellValue(lineSheet, cell, val); err != nil {
					return err
				}
			}
			lineRowNum++
		}
	}

	if err := f.Write(w); err != nil {
		return fmt.Errorf("write xlsx: %w", err)
	}
	return nil
}

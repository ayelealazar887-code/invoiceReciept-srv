package llm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"document-srv/internal/domain"
)

// ExtractionJSONSchema is the strict JSON Schema enforced on all LLM extraction responses.
// Missing values MUST be null; monetary amounts MUST be integer minor units.
var ExtractionJSONSchema = []byte(`{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "title": "InvoiceOrReceiptExtraction",
  "type": "object",
  "additionalProperties": false,
  "required": [
    "kind",
    "currency",
    "vendor_name",
    "vendor_tax_id",
    "invoice_number",
    "issue_date",
    "due_date",
    "subtotal_minor",
    "tax_minor",
    "discount_minor",
    "total_minor",
    "line_items"
  ],
  "properties": {
    "kind": { "type": "string", "enum": ["invoice", "receipt", "unknown"] },
    "currency": { "type": ["string", "null"], "pattern": "^[A-Z]{3}$" },
    "vendor_name": { "type": ["string", "null"] },
    "vendor_tax_id": { "type": ["string", "null"] },
    "invoice_number": { "type": ["string", "null"] },
    "issue_date": { "type": ["string", "null"], "pattern": "^[0-9]{4}-[0-9]{2}-[0-9]{2}$" },
    "due_date": { "type": ["string", "null"], "pattern": "^[0-9]{4}-[0-9]{2}-[0-9]{2}$" },
    "subtotal_minor": { "type": ["integer", "null"] },
    "tax_minor": { "type": ["integer", "null"] },
    "discount_minor": { "type": ["integer", "null"] },
    "total_minor": { "type": ["integer", "null"] },
    "line_items": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["description", "quantity", "unit_price_minor", "tax_minor", "amount_minor"],
        "properties": {
          "description": { "type": ["string", "null"] },
          "quantity": { "type": ["string", "null"], "pattern": "^-?[0-9]+(\\.[0-9]+)?$" },
          "unit_price_minor": { "type": ["integer", "null"] },
          "tax_minor": { "type": ["integer", "null"] },
          "amount_minor": { "type": ["integer", "null"] }
        }
      }
    }
  }
}`)

type rawExtractionDTO struct {
	Kind          string           `json:"kind"`
	Currency      *string          `json:"currency"`
	VendorName    *string          `json:"vendor_name"`
	VendorTaxID   *string          `json:"vendor_tax_id"`
	InvoiceNumber *string          `json:"invoice_number"`
	IssueDate     *string          `json:"issue_date"`
	DueDate       *string          `json:"due_date"`
	SubtotalMinor *int64           `json:"subtotal_minor"`
	TaxMinor      *int64           `json:"tax_minor"`
	DiscountMinor *int64           `json:"discount_minor"`
	TotalMinor    *int64           `json:"total_minor"`
	LineItems     []rawLineItemDTO `json:"line_items"`
}

type rawLineItemDTO struct {
	Description    *string `json:"description"`
	Quantity       *string `json:"quantity"`
	UnitPriceMinor *int64  `json:"unit_price_minor"`
	TaxMinor       *int64  `json:"tax_minor"`
	AmountMinor    *int64  `json:"amount_minor"`
}

// SchemaValidator compiles and validates LLM JSON outputs against the extraction schema.
type SchemaValidator struct {
	compiled *jsonschema.Schema
}

func NewSchemaValidator(schemaBytes []byte) (*SchemaValidator, error) {
	if len(schemaBytes) == 0 {
		schemaBytes = ExtractionJSONSchema
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schemaBytes))
	if err != nil {
		return nil, fmt.Errorf("parse json schema: %w", err)
	}
	c := jsonschema.NewCompiler()
	const url = "https://document-srv.local/schemas/extraction.json"
	if err := c.AddResource(url, doc); err != nil {
		return nil, fmt.Errorf("add schema resource: %w", err)
	}
	compiled, err := c.Compile(url)
	if err != nil {
		return nil, fmt.Errorf("compile json schema: %w", err)
	}
	return &SchemaValidator{compiled: compiled}, nil
}

// ValidateAndParse checks raw JSON against the strict schema and parses it into domain.ExtractedFields.
func (v *SchemaValidator) ValidateAndParse(raw []byte) (domain.ExtractedFields, error) {
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return domain.ExtractedFields{}, fmt.Errorf("%w: invalid JSON: %v", domain.ErrSchemaInvalid, err)
	}
	if err := v.compiled.Validate(inst); err != nil {
		return domain.ExtractedFields{}, fmt.Errorf("%w: %v", domain.ErrSchemaInvalid, err)
	}

	var dto rawExtractionDTO
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&dto); err != nil {
		return domain.ExtractedFields{}, fmt.Errorf("%w: decode: %v", domain.ErrSchemaInvalid, err)
	}

	issueDate, err := parseDatePtr(dto.IssueDate)
	if err != nil {
		return domain.ExtractedFields{}, fmt.Errorf("%w: issue_date: %v", domain.ErrSchemaInvalid, err)
	}
	dueDate, err := parseDatePtr(dto.DueDate)
	if err != nil {
		return domain.ExtractedFields{}, fmt.Errorf("%w: due_date: %v", domain.ErrSchemaInvalid, err)
	}

	items := make([]domain.LineItem, len(dto.LineItems))
	for i, li := range dto.LineItems {
		items[i] = domain.LineItem{
			Position:       i,
			Description:    li.Description,
			Quantity:       li.Quantity,
			UnitPriceMinor: li.UnitPriceMinor,
			TaxMinor:       li.TaxMinor,
			AmountMinor:    li.AmountMinor,
		}
	}

	return domain.ExtractedFields{
		Kind:          domain.DocumentKind(dto.Kind),
		Currency:      dto.Currency,
		VendorName:    dto.VendorName,
		VendorTaxID:   dto.VendorTaxID,
		InvoiceNumber: dto.InvoiceNumber,
		IssueDate:     issueDate,
		DueDate:       dueDate,
		SubtotalMinor: dto.SubtotalMinor,
		TaxMinor:      dto.TaxMinor,
		DiscountMinor: dto.DiscountMinor,
		TotalMinor:    dto.TotalMinor,
		LineItems:     items,
	}, nil
}

func parseDatePtr(s *string) (*time.Time, error) {
	if s == nil {
		return nil, nil
	}
	t, err := time.Parse("2006-01-02", *s)
	if err != nil {
		return nil, err
	}
	u := t.UTC()
	return &u, nil
}

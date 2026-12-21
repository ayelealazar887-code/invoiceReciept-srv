package domain

import (
	"bytes"
	"fmt"
	"math/big"
	"strings"
)

const MaxUploadSizeBytes int64 = 20 << 20 // 20 MiB

var AllowedContentTypes = map[string]bool{
	"application/pdf": true,
	"image/jpeg":      true,
	"image/png":       true,
	"image/webp":      true,
}

// ValidateUpload verifies size and sniffed MIME type against the allowlist.
func ValidateUpload(filename string, sizeBytes int64, header []byte) (string, error) {
	if strings.TrimSpace(filename) == "" {
		return "", fmt.Errorf("%w: filename is required", ErrInvalidInput)
	}
	if sizeBytes <= 0 {
		return "", fmt.Errorf("%w: empty file", ErrInvalidInput)
	}
	if sizeBytes > MaxUploadSizeBytes {
		return "", fmt.Errorf("%w: %d bytes > limit %d", ErrFileTooLarge, sizeBytes, MaxUploadSizeBytes)
	}
	detected := detectContentType(header)
	if !AllowedContentTypes[detected] {
		return "", fmt.Errorf("%w: %s", ErrUnsupportedType, detected)
	}
	return detected, nil
}

func detectContentType(header []byte) string {
	switch {
	case bytes.HasPrefix(header, []byte("%PDF-")):
		return "application/pdf"
	case len(header) >= 8 && bytes.Equal(header[:8], []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}):
		return "image/png"
	case len(header) >= 3 && header[0] == 0xFF && header[1] == 0xD8 && header[2] == 0xFF:
		return "image/jpeg"
	case len(header) >= 12 && bytes.Equal(header[:4], []byte("RIFF")) && bytes.Equal(header[8:12], []byte("WEBP")):
		return "image/webp"
	default:
		return "application/octet-stream"
	}
}

type FlagSeverity string

const (
	SeverityWarning FlagSeverity = "warning"
	SeverityError   FlagSeverity = "error"
)

type ValidationFlag struct {
	Code     string       `json:"code"`
	Severity FlagSeverity `json:"severity"`
	Field    string       `json:"field"`
	Message  string       `json:"message"`
}

// ValidateDocument runs exact arithmetic and consistency checks with no floating-point math.
// Missing fields are flagged rather than guessed.
func ValidateDocument(d *Document) []ValidationFlag {
	flags := make([]ValidationFlag, 0)

	// Currency check
	if d.Currency == nil {
		flags = append(flags, ValidationFlag{
			Code:     "MISSING_FIELD",
			Severity: SeverityWarning,
			Field:    "currency",
			Message:  "currency is missing",
		})
	} else if _, err := NormalizeCurrency(*d.Currency); err != nil {
		flags = append(flags, ValidationFlag{
			Code:     "INVALID_CURRENCY",
			Severity: SeverityError,
			Field:    "currency",
			Message:  fmt.Sprintf("invalid ISO-4217 currency code %q", *d.Currency),
		})
	}

	// Required metadata warnings
	if d.VendorName == nil {
		flags = append(flags, ValidationFlag{
			Code:     "MISSING_FIELD",
			Severity: SeverityWarning,
			Field:    "vendor_name",
			Message:  "vendor name is missing",
		})
	}
	if d.IssueDate == nil {
		flags = append(flags, ValidationFlag{
			Code:     "MISSING_FIELD",
			Severity: SeverityWarning,
			Field:    "issue_date",
			Message:  "issue date is missing",
		})
	}
	if d.TotalMinor == nil {
		flags = append(flags, ValidationFlag{
			Code:     "MISSING_FIELD",
			Severity: SeverityWarning,
			Field:    "total_minor",
			Message:  "total amount is missing",
		})
	} else if *d.TotalMinor < 0 {
		flags = append(flags, ValidationFlag{
			Code:     "NEGATIVE_TOTAL",
			Severity: SeverityWarning,
			Field:    "total_minor",
			Message:  "total amount is negative",
		})
	}

	// Date consistency
	if d.IssueDate != nil && d.DueDate != nil && d.DueDate.Before(*d.IssueDate) {
		flags = append(flags, ValidationFlag{
			Code:     "INVALID_DATE_RANGE",
			Severity: SeverityError,
			Field:    "due_date",
			Message:  "due date is earlier than issue date",
		})
	}

	// Line item arithmetic checks (exact rational arithmetic via math/big.Rat)
	var (
		lineAmountSum    int64
		allLinesAmounted = len(d.LineItems) > 0
		lineTaxSum       int64
		allLinesTaxed    = len(d.LineItems) > 0
	)

	for i, item := range d.LineItems {
		fieldPrefix := fmt.Sprintf("line_items[%d]", i)

		var qtyRat *big.Rat
		if item.Quantity != nil {
			r, ok := new(big.Rat).SetString(*item.Quantity)
			if !ok {
				flags = append(flags, ValidationFlag{
					Code:     "INVALID_QUANTITY",
					Severity: SeverityError,
					Field:    fieldPrefix + ".quantity",
					Message:  fmt.Sprintf("invalid decimal quantity %q", *item.Quantity),
				})
			} else {
				qtyRat = r
			}
		}

		if qtyRat != nil && item.UnitPriceMinor != nil && item.AmountMinor != nil {
			prod := new(big.Rat).Mul(qtyRat, big.NewRat(*item.UnitPriceMinor, 1))
			expected := roundHalfUp(prod)
			if expected != *item.AmountMinor {
				flags = append(flags, ValidationFlag{
					Code:     "LINE_AMOUNT_MISMATCH",
					Severity: SeverityError,
					Field:    fieldPrefix + ".amount_minor",
					Message: fmt.Sprintf(
						"line %d: quantity * unit_price (%d) does not equal amount (%d)",
						i+1, expected, *item.AmountMinor,
					),
				})
			}
		}

		if item.AmountMinor != nil {
			lineAmountSum += *item.AmountMinor
		} else {
			allLinesAmounted = false
		}

		if item.TaxMinor != nil {
			lineTaxSum += *item.TaxMinor
		} else {
			allLinesTaxed = false
		}
	}

	// Line items sum vs subtotal
	if allLinesAmounted && d.SubtotalMinor != nil && lineAmountSum != *d.SubtotalMinor {
		flags = append(flags, ValidationFlag{
			Code:     "SUBTOTAL_MISMATCH",
			Severity: SeverityError,
			Field:    "subtotal_minor",
			Message: fmt.Sprintf(
				"sum of line items (%d) does not equal subtotal (%d)",
				lineAmountSum, *d.SubtotalMinor,
			),
		})
	}

	// Line item tax sum vs document tax
	if allLinesTaxed && d.TaxMinor != nil && lineTaxSum != *d.TaxMinor {
		flags = append(flags, ValidationFlag{
			Code:     "TAX_SUM_MISMATCH",
			Severity: SeverityError,
			Field:    "tax_minor",
			Message: fmt.Sprintf(
				"sum of line item taxes (%d) does not equal tax (%d)",
				lineTaxSum, *d.TaxMinor,
			),
		})
	}

	// Subtotal (or line item sum) + tax - discount == total
	if d.TotalMinor != nil {
		var taxVal, discountVal int64
		if d.TaxMinor != nil {
			taxVal = *d.TaxMinor
		}
		if d.DiscountMinor != nil {
			discountVal = *d.DiscountMinor
		}

		if d.SubtotalMinor != nil {
			expectedTotal := *d.SubtotalMinor + taxVal - discountVal
			if expectedTotal != *d.TotalMinor {
				flags = append(flags, ValidationFlag{
					Code:     "TOTAL_MISMATCH",
					Severity: SeverityError,
					Field:    "total_minor",
					Message: fmt.Sprintf(
						"subtotal (%d) + tax (%d) - discount (%d) = %d, does not equal total (%d)",
						*d.SubtotalMinor, taxVal, discountVal, expectedTotal, *d.TotalMinor,
					),
				})
			}
		} else if allLinesAmounted {
			expectedTotal := lineAmountSum + taxVal - discountVal
			if expectedTotal != *d.TotalMinor {
				flags = append(flags, ValidationFlag{
					Code:     "TOTAL_MISMATCH",
					Severity: SeverityError,
					Field:    "total_minor",
					Message: fmt.Sprintf(
						"line items (%d) + tax (%d) - discount (%d) = %d, does not equal total (%d)",
						lineAmountSum, taxVal, discountVal, expectedTotal, *d.TotalMinor,
					),
				})
			}
		}
	}

	return flags
}

// roundHalfUp rounds an exact rational number to the nearest int64 away from zero on .5.
func roundHalfUp(r *big.Rat) int64 {
	num := new(big.Int).Set(r.Num())
	den := new(big.Int).Set(r.Denom())
	neg := num.Sign() < 0
	if neg {
		num.Neg(num)
	}
	q, rem := new(big.Int).QuoRem(num, den, new(big.Int))
	// Round up if 2*rem >= den
	twiceRem := new(big.Int).Lsh(rem, 1)
	if twiceRem.Cmp(den) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	if neg {
		q.Neg(q)
	}
	return q.Int64()
}

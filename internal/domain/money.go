package domain

import (
	"fmt"
	"regexp"
	"strings"
)

// ID is an opaque entity identifier (UUID string format at boundaries).
type ID string

func (id ID) String() string { return string(id) }

func (id ID) IsEmpty() bool { return strings.TrimSpace(string(id)) == "" }

var currencyCodeRe = regexp.MustCompile(`^[A-Z]{3}$`)

// NormalizeCurrency trims and uppercases an ISO-4217 currency code and validates its shape.
func NormalizeCurrency(code string) (string, error) {
	c := strings.ToUpper(strings.TrimSpace(code))
	if !currencyCodeRe.MatchString(c) {
		return "", fmt.Errorf("%w: invalid currency code %q", ErrInvalidInput, code)
	}
	return c, nil
}

// Money stores monetary value strictly as integer minor units plus an ISO-4217 currency code.
// Never uses floating-point arithmetic.
type Money struct {
	AmountMinor int64
	Currency    string
}

func NewMoney(amountMinor int64, currency string) (Money, error) {
	c, err := NormalizeCurrency(currency)
	if err != nil {
		return Money{}, err
	}
	return Money{AmountMinor: amountMinor, Currency: c}, nil
}

func (m Money) Add(other Money) (Money, error) {
	if m.Currency != other.Currency {
		return Money{}, fmt.Errorf("%w: %s vs %s", ErrCurrencyMismatch, m.Currency, other.Currency)
	}
	return Money{AmountMinor: m.AmountMinor + other.AmountMinor, Currency: m.Currency}, nil
}

func (m Money) Sub(other Money) (Money, error) {
	if m.Currency != other.Currency {
		return Money{}, fmt.Errorf("%w: %s vs %s", ErrCurrencyMismatch, m.Currency, other.Currency)
	}
	return Money{AmountMinor: m.AmountMinor - other.AmountMinor, Currency: m.Currency}, nil
}

// FormatMinor formats an integer minor-unit amount with the given decimal scale (e.g. 2 for USD/EUR)
// using pure integer arithmetic.
func FormatMinor(amountMinor int64, decimals int) string {
	if decimals <= 0 {
		return fmt.Sprintf("%d", amountMinor)
	}
	sign := ""
	val := amountMinor
	if val < 0 {
		sign = "-"
		val = -val
	}
	factor := int64(1)
	for range decimals {
		factor *= 10
	}
	whole := val / factor
	frac := val % factor
	return fmt.Sprintf("%s%d.%0*d", sign, whole, decimals, frac)
}

// CurrencyDecimals returns the standard ISO-4217 minor-unit exponent for formatting.
// Defaults to 2 for standard currencies.
func CurrencyDecimals(currency string) int {
	switch strings.ToUpper(strings.TrimSpace(currency)) {
	case "JPY", "KRW", "VND", "CLP", "ISK":
		return 0
	case "BHD", "IQD", "JOD", "KWD", "OMR", "TND":
		return 3
	default:
		return 2
	}
}

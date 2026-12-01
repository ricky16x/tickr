// Package money provides fixed-point integer minor-unit monetary arithmetic.
// Authoritative financial calculations must never use floating-point arithmetic.
package money

import (
	"errors"
	"fmt"
	"math"
)

// Currency identifies an ISO 4217 currency supported by TICKR markets.
type Currency string

const (
	INR Currency = "INR"
	USD Currency = "USD"
)

var (
	ErrCurrencyMismatch = errors.New("currency mismatch")
	ErrUnsupportedCur   = errors.New("unsupported currency")
	ErrOverflow         = errors.New("integer overflow")
	ErrNegativeQty      = errors.New("quantity must not be negative")
)

// Money stores monetary value in integer minor units (scale = 2, e.g., paise or cents).
type Money struct {
	MinorUnits int64
	Currency   Currency
}

// New constructs a Money value after validating the currency.
func New(minorUnits int64, currency Currency) (Money, error) {
	if !currency.Valid() {
		return Money{}, fmt.Errorf("%w: %s", ErrUnsupportedCur, currency)
	}
	return Money{MinorUnits: minorUnits, Currency: currency}, nil
}

// Valid reports whether the currency is supported.
func (c Currency) Valid() bool {
	return c == INR || c == USD
}

// Add returns m + other with overflow and currency checks.
func (m Money) Add(other Money) (Money, error) {
	if m.Currency != other.Currency {
		return Money{}, ErrCurrencyMismatch
	}
	if (other.MinorUnits > 0 && m.MinorUnits > math.MaxInt64-other.MinorUnits) ||
		(other.MinorUnits < 0 && m.MinorUnits < math.MinInt64-other.MinorUnits) {
		return Money{}, ErrOverflow
	}
	return Money{MinorUnits: m.MinorUnits + other.MinorUnits, Currency: m.Currency}, nil
}

// Sub returns m - other with overflow and currency checks.
func (m Money) Sub(other Money) (Money, error) {
	if m.Currency != other.Currency {
		return Money{}, ErrCurrencyMismatch
	}
	if (other.MinorUnits < 0 && m.MinorUnits > math.MaxInt64+other.MinorUnits) ||
		(other.MinorUnits > 0 && m.MinorUnits < math.MinInt64+other.MinorUnits) {
		return Money{}, ErrOverflow
	}
	return Money{MinorUnits: m.MinorUnits - other.MinorUnits, Currency: m.Currency}, nil
}

// MulQuantity multiplies a unit price by a non-negative integer quantity.
func (m Money) MulQuantity(qty int64) (Money, error) {
	if qty < 0 {
		return Money{}, ErrNegativeQty
	}
	if qty == 0 || m.MinorUnits == 0 {
		return Money{MinorUnits: 0, Currency: m.Currency}, nil
	}
	if m.MinorUnits > math.MaxInt64/qty || m.MinorUnits < math.MinInt64/qty {
		return Money{}, ErrOverflow
	}
	return Money{MinorUnits: m.MinorUnits * qty, Currency: m.Currency}, nil
}

// String formats Money using exact integer division without floating-point conversion.
func (m Money) String() string {
	sign := ""
	abs := m.MinorUnits
	if abs < 0 {
		sign = "-"
		if abs == math.MinInt64 {
			return fmt.Sprintf("%s overflow", m.Currency)
		}
		abs = -abs
	}
	major := abs / 100
	minor := abs % 100
	return fmt.Sprintf("%s %s%d.%02d", m.Currency, sign, major, minor)
}

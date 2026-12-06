// Package money provides fixed-point integer minor-unit monetary arithmetic.
// Authoritative financial calculations must never use floating-point arithmetic.
package money

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Currency identifies an ISO 4217 currency supported by TICKR markets.
type Currency string

const (
	INR Currency = "INR"
	USD Currency = "USD"
)

// RoundingMode controls integer division rounding behavior.
type RoundingMode int

const (
	// RoundHalfEven implements banker's rounding (round half to even).
	RoundHalfEven RoundingMode = iota
	// RoundHalfUp rounds halves away from zero.
	RoundHalfUp
	// RoundDown truncates toward zero.
	RoundDown
)

var (
	ErrCurrencyMismatch = errors.New("currency mismatch")
	ErrUnsupportedCur   = errors.New("unsupported currency")
	ErrOverflow         = errors.New("integer overflow")
	ErrNegativeQty      = errors.New("quantity must not be negative")
	ErrDivisionByZero   = errors.New("division by zero")
	ErrInvalidDecimal   = errors.New("invalid decimal money string")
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

// ParseDecimal parses an exact decimal string (e.g. "2945.50", "-100.05") into Money without floats.
func ParseDecimal(raw string, currency Currency) (Money, error) {
	if !currency.Valid() {
		return Money{}, fmt.Errorf("%w: %s", ErrUnsupportedCur, currency)
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return Money{}, ErrInvalidDecimal
	}
	neg := false
	switch s[0] {
	case '-':
		neg = true
		s = s[1:]
	case '+':
		s = s[1:]
	}
	if s == "" {
		return Money{}, ErrInvalidDecimal
	}

	parts := strings.Split(s, ".")
	if len(parts) > 2 {
		return Money{}, ErrInvalidDecimal
	}
	if len(parts) == 2 && parts[1] == "" {
		return Money{}, ErrInvalidDecimal
	}
	wholeStr := parts[0]
	if wholeStr == "" {
		wholeStr = "0"
	} else {
		for i := 0; i < len(wholeStr); i++ {
			if wholeStr[i] < '0' || wholeStr[i] > '9' {
				return Money{}, ErrInvalidDecimal
			}
		}
	}
	whole, err := strconv.ParseInt(wholeStr, 10, 64)
	if err != nil || whole < 0 {
		return Money{}, ErrInvalidDecimal
	}

	frac := int64(0)
	if len(parts) == 2 {
		f := parts[1]
		if len(f) > 2 {
			return Money{}, fmt.Errorf("%w: precision exceeds 2 decimals", ErrInvalidDecimal)
		}
		for _, ch := range f {
			if ch < '0' || ch > '9' {
				return Money{}, ErrInvalidDecimal
			}
		}
		if len(f) == 1 {
			f += "0"
		}
		frac, _ = strconv.ParseInt(f, 10, 64)
	}

	if whole > (math.MaxInt64-frac)/100 {
		return Money{}, ErrOverflow
	}
	minor := whole*100 + frac
	if neg {
		minor = -minor
	}
	return Money{MinorUnits: minor, Currency: currency}, nil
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

// Div divides m by a non-zero integer divisor using the specified RoundingMode.
func (m Money) Div(divisor int64, mode RoundingMode) (Money, error) {
	if divisor == 0 {
		return Money{}, ErrDivisionByZero
	}
	if m.MinorUnits == math.MinInt64 && divisor == -1 {
		return Money{}, ErrOverflow
	}
	q := m.MinorUnits / divisor
	r := m.MinorUnits % divisor
	if r == 0 || mode == RoundDown {
		return Money{MinorUnits: q, Currency: m.Currency}, nil
	}

	absR := r
	if absR < 0 {
		absR = -absR
	}
	absD := divisor
	if absD < 0 {
		absD = -absD
	}

	sign := int64(1)
	if (m.MinorUnits < 0) != (divisor < 0) {
		sign = -1
	}

	cmp := absR * 2
	switch mode {
	case RoundHalfUp:
		if cmp >= absD {
			q += sign
		}
	case RoundHalfEven:
		if cmp > absD || (cmp == absD && q%2 != 0) {
			q += sign
		}
	}
	return Money{MinorUnits: q, Currency: m.Currency}, nil
}

// DecimalString formats MinorUnits as a decimal string without currency prefix (e.g. "2945.50").
func (m Money) DecimalString() string {
	sign := ""
	abs := m.MinorUnits
	if abs < 0 {
		sign = "-"
		if abs == math.MinInt64 {
			return "overflow"
		}
		abs = -abs
	}
	return fmt.Sprintf("%s%d.%02d", sign, abs/100, abs%100)
}

// String formats Money using exact integer division without floating-point conversion.
func (m Money) String() string {
	return fmt.Sprintf("%s %s", m.Currency, m.DecimalString())
}

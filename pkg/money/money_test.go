package money

import (
	"errors"
	"math"
	"testing"
)

func TestMoneyArithmetic(t *testing.T) {
	a, err := New(15025, INR)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	b, err := New(4975, INR)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	sum, err := a.Add(b)
	if err != nil {
		t.Fatalf("unexpected add error: %v", err)
	}
	if sum.MinorUnits != 20000 || sum.String() != "INR 200.00" {
		t.Fatalf("unexpected sum: %+v (%s)", sum, sum.String())
	}

	diff, err := b.Sub(a)
	if err != nil {
		t.Fatalf("unexpected sub error: %v", err)
	}
	if diff.MinorUnits != -10050 || diff.String() != "INR -100.50" {
		t.Fatalf("unexpected diff: %+v (%s)", diff, diff.String())
	}

	total, err := a.MulQuantity(3)
	if err != nil {
		t.Fatalf("unexpected mul error: %v", err)
	}
	if total.MinorUnits != 45075 {
		t.Fatalf("expected 45075, got %d", total.MinorUnits)
	}
}

func TestMoneyDivAndDecimalParsing(t *testing.T) {
	m, err := ParseDecimal("2945.5", INR)
	if err != nil || m.MinorUnits != 294550 || m.DecimalString() != "2945.50" {
		t.Fatalf("unexpected ParseDecimal result: %+v err=%v", m, err)
	}

	neg, err := ParseDecimal("-10.05", USD)
	if err != nil || neg.MinorUnits != -1005 || neg.DecimalString() != "-10.05" {
		t.Fatalf("unexpected negative ParseDecimal: %+v err=%v", neg, err)
	}

	if _, err := ParseDecimal("10.123", USD); !errors.Is(err, ErrInvalidDecimal) {
		t.Fatalf("expected ErrInvalidDecimal for 3 decimals, got %v", err)
	}
	for _, bad := range []string{"++5", "+-5.10", "--1", "1e2", "1+2", ".", "-.", "+.", "10."} {
		if _, err := ParseDecimal(bad, USD); !errors.Is(err, ErrInvalidDecimal) {
			t.Fatalf("expected ErrInvalidDecimal for %q, got %v", bad, err)
		}
	}

	five, _ := New(5, USD)
	dEven, err := five.Div(2, RoundHalfEven)
	if err != nil || dEven.MinorUnits != 2 {
		t.Fatalf("expected RoundHalfEven 5/2=2, got %d err=%v", dEven.MinorUnits, err)
	}
	seven, _ := New(7, USD)
	dEvenUp, _ := seven.Div(2, RoundHalfEven)
	if dEvenUp.MinorUnits != 4 {
		t.Fatalf("expected RoundHalfEven 7/2=4, got %d", dEvenUp.MinorUnits)
	}
	dHalfUp, _ := five.Div(2, RoundHalfUp)
	if dHalfUp.MinorUnits != 3 {
		t.Fatalf("expected RoundHalfUp 5/2=3, got %d", dHalfUp.MinorUnits)
	}
	if _, err := five.Div(0, RoundDown); !errors.Is(err, ErrDivisionByZero) {
		t.Fatalf("expected ErrDivisionByZero, got %v", err)
	}
}

func TestMoneySafetyGuards(t *testing.T) {
	inr, _ := New(100, INR)
	usd, _ := New(100, USD)

	if _, err := inr.Add(usd); !errors.Is(err, ErrCurrencyMismatch) {
		t.Fatalf("expected ErrCurrencyMismatch, got %v", err)
	}
	if _, err := New(100, Currency("EUR")); !errors.Is(err, ErrUnsupportedCur) {
		t.Fatalf("expected ErrUnsupportedCur, got %v", err)
	}

	maxMoney, _ := New(math.MaxInt64, USD)
	if _, err := maxMoney.Add(usd); !errors.Is(err, ErrOverflow) {
		t.Fatalf("expected ErrOverflow, got %v", err)
	}
	if _, err := inr.MulQuantity(-1); !errors.Is(err, ErrNegativeQty) {
		t.Fatalf("expected ErrNegativeQty, got %v", err)
	}
}

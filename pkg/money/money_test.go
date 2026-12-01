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

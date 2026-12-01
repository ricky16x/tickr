package domain

import (
	"errors"
	"testing"

	"tickr/pkg/money"
)

func TestValidateBalancedEntries(t *testing.T) {
	err := ValidateBalancedEntries(money.INR, []EntrySpec{
		{LedgerAccountID: "SYSTEM:INR:CAPITAL", EntryType: EntryDebit, AmountMinor: 100000, Currency: money.INR},
		{LedgerAccountID: "USER:acc1:AVAILABLE", EntryType: EntryCredit, AmountMinor: 100000, Currency: money.INR},
	})
	if err != nil {
		t.Fatalf("expected valid balanced transaction, got %v", err)
	}

	err = ValidateBalancedEntries(money.USD, []EntrySpec{
		{LedgerAccountID: "USER:acc1:AVAILABLE", EntryType: EntryDebit, AmountMinor: 500, Currency: money.USD},
		{LedgerAccountID: "USER:acc1:RESERVED", EntryType: EntryCredit, AmountMinor: 400, Currency: money.USD},
	})
	if !errors.Is(err, ErrUnbalancedTransaction) {
		t.Fatalf("expected ErrUnbalancedTransaction, got %v", err)
	}

	err = ValidateBalancedEntries(money.USD, []EntrySpec{
		{LedgerAccountID: "USER:acc1:AVAILABLE", EntryType: EntryDebit, AmountMinor: 500, Currency: money.INR},
		{LedgerAccountID: "USER:acc1:RESERVED", EntryType: EntryCredit, AmountMinor: 500, Currency: money.USD},
	})
	if !errors.Is(err, money.ErrCurrencyMismatch) {
		t.Fatalf("expected ErrCurrencyMismatch, got %v", err)
	}
}

func TestBalanceDeltaSignConventions(t *testing.T) {
	d1, err := BalanceDelta(NormalCredit, EntryCredit, 2500)
	if err != nil || d1 != 2500 {
		t.Fatalf("expected +2500 for credit-normal credit, got %d err=%v", d1, err)
	}
	d2, err := BalanceDelta(NormalCredit, EntryDebit, 2500)
	if err != nil || d2 != -2500 {
		t.Fatalf("expected -2500 for credit-normal debit, got %d err=%v", d2, err)
	}
	d3, err := BalanceDelta(NormalDebit, EntryDebit, 2500)
	if err != nil || d3 != 2500 {
		t.Fatalf("expected +2500 for debit-normal debit, got %d err=%v", d3, err)
	}
}

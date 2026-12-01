// Package domain defines double-entry accounting rules, balance sign conventions,
// and transaction invariant checks for the TICKR Ledger Service.
package domain

import (
	"errors"
	"fmt"
	"math"

	"tickr/pkg/money"
)

var (
	ErrUnbalancedTransaction = errors.New("ledger transaction debits and credits do not balance")
	ErrInsufficientFunds     = errors.New("insufficient available funds")
	ErrInvalidEntry          = errors.New("invalid ledger entry")
	ErrInvalidReservation    = errors.New("invalid reservation state or amount")
)

const (
	EntryDebit  = "DEBIT"
	EntryCredit = "CREDIT"

	NormalDebit  = "DEBIT"
	NormalCredit = "CREDIT"

	AccountSystemCapital    = "SYSTEM_CAPITAL"
	AccountSystemSettlement = "SYSTEM_SETTLEMENT"
	AccountUserAvailable    = "USER_AVAILABLE"
	AccountUserReserved     = "USER_RESERVED"

	TxInitialFunding = "INITIAL_FUNDING"
	TxReservation    = "RESERVATION"
	TxRelease        = "RELEASE"
	TxExpiry         = "EXPIRY"
	TxSettlement     = "SETTLEMENT"
	TxCompensation   = "COMPENSATION"
)

// EntrySpec defines one leg of a double-entry ledger transaction.
type EntrySpec struct {
	LedgerAccountID string
	EntryType       string // DEBIT or CREDIT
	AmountMinor     int64
	Currency        money.Currency
}

// ValidateBalancedEntries verifies that entries contain >= 2 positive legs in the same currency
// and that total debits strictly equal total credits without integer overflow.
func ValidateBalancedEntries(currency money.Currency, entries []EntrySpec) error {
	if !currency.Valid() {
		return fmt.Errorf("%w: %s", money.ErrUnsupportedCur, currency)
	}
	if len(entries) < 2 {
		return fmt.Errorf("%w: at least two entries required", ErrInvalidEntry)
	}

	var debitSum, creditSum int64
	for _, e := range entries {
		if e.LedgerAccountID == "" {
			return fmt.Errorf("%w: ledger_account_id is required", ErrInvalidEntry)
		}
		if e.Currency != currency {
			return fmt.Errorf("%w: entry currency %s != tx currency %s", money.ErrCurrencyMismatch, e.Currency, currency)
		}
		if e.AmountMinor <= 0 {
			return fmt.Errorf("%w: amount_minor must be positive", ErrInvalidEntry)
		}
		switch e.EntryType {
		case EntryDebit:
			if debitSum > math.MaxInt64-e.AmountMinor {
				return money.ErrOverflow
			}
			debitSum += e.AmountMinor
		case EntryCredit:
			if creditSum > math.MaxInt64-e.AmountMinor {
				return money.ErrOverflow
			}
			creditSum += e.AmountMinor
		default:
			return fmt.Errorf("%w: unsupported entry_type %q", ErrInvalidEntry, e.EntryType)
		}
	}

	if debitSum == 0 || debitSum != creditSum {
		return fmt.Errorf("%w: debits=%d credits=%d", ErrUnbalancedTransaction, debitSum, creditSum)
	}
	return nil
}

// BalanceDelta computes the signed change to an account's balance given its normal balance convention.
//   - For CREDIT-normal accounts (USER_AVAILABLE, USER_RESERVED, SYSTEM_SETTLEMENT): CREDIT adds, DEBIT subtracts.
//   - For DEBIT-normal accounts (SYSTEM_CAPITAL): DEBIT adds, CREDIT subtracts.
func BalanceDelta(normalBalance, entryType string, amountMinor int64) (int64, error) {
	if amountMinor <= 0 {
		return 0, ErrInvalidEntry
	}
	switch normalBalance {
	case NormalCredit:
		switch entryType {
		case EntryCredit:
			return amountMinor, nil
		case EntryDebit:
			return -amountMinor, nil
		}
	case NormalDebit:
		switch entryType {
		case EntryDebit:
			return amountMinor, nil
		case EntryCredit:
			return -amountMinor, nil
		}
	}
	return 0, fmt.Errorf("%w: invalid normal_balance=%q entry_type=%q", ErrInvalidEntry, normalBalance, entryType)
}

// InvertEntryType returns the opposite entry side for compensating transactions.
func InvertEntryType(entryType string) (string, error) {
	switch entryType {
	case EntryDebit:
		return EntryCredit, nil
	case EntryCredit:
		return EntryDebit, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrInvalidEntry, entryType)
	}
}

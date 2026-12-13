// Package store implements ACID double-entry ledger, fund reservation, settlement,
// compensating correction, and reconciliation operations against PostgreSQL.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"tickr/apps/trading-platform/ledger-service/internal/domain"
	"tickr/pkg/database"
	apperrors "tickr/pkg/errors"
	"tickr/pkg/events"
	"tickr/pkg/kafka"
	"tickr/pkg/money"
	"tickr/pkg/outbox"
)

// AccountBalance represents user-scoped cash balances for a trading account.
type AccountBalance struct {
	TradingAccountID string
	OwnerUserID      string
	Currency         money.Currency
	AvailableMinor   int64
	ReservedMinor    int64
	TotalMinor       int64
	Status           string
}

// ReservationRecord represents a fund reservation lifecycle record.
type ReservationRecord struct {
	ID                    string
	TradingAccountID      string
	OwnerUserID           string
	ReferenceID           string
	Currency              money.Currency
	OriginalAmountMinor   int64
	RemainingAmountMinor  int64
	SettledAmountMinor    int64
	Status                string
	CreatedAt             time.Time
}

// SettlementResult captures the outcome of a settlement instruction.
type SettlementResult struct {
	SettlementID           string
	LedgerTransactionID    string
	SettledAt              time.Time
	RemainingReservedMinor int64
	Currency               money.Currency
}

// CreditProceedsResult captures the outcome of crediting SELL trade proceeds to available funds.
type CreditProceedsResult struct {
	SettlementID        string
	LedgerTransactionID string
	SettledAt           time.Time
	AvailableMinor      int64
	Currency            money.Currency
}

// ReconciliationReport summarizes consistency verification across the ledger.
type ReconciliationReport struct {
	RunID               string
	Status              string
	CheckedTransactions int64
	CheckedAccounts     int64
	DiscrepancyCount    int64
	Details             []string
}

// PostgresLedgerStore owns all authoritative double-entry financial persistence in tickr_ledger.
type PostgresLedgerStore struct {
	pool          *pgxpool.Pool
	seededBuckets sync.Map
}

// NewPostgresLedgerStore creates a PostgresLedgerStore backed by pool.
func NewPostgresLedgerStore(pool *pgxpool.Pool) *PostgresLedgerStore {
	return &PostgresLedgerStore{pool: pool}
}

func availAccountID(tradingAccountID string) string {
	return fmt.Sprintf("USER:%s:AVAILABLE", tradingAccountID)
}

func reservedAccountID(tradingAccountID string) string {
	return fmt.Sprintf("USER:%s:RESERVED", tradingAccountID)
}

func systemCapitalID(cur money.Currency) string {
	return fmt.Sprintf("SYSTEM:%s:CAPITAL", cur)
}

const numSettlementBuckets = 8

func systemSettlementID(cur money.Currency) string {
	return fmt.Sprintf("SYSTEM:%s:SETTLEMENT", cur)
}

func systemSettlementBucketID(cur money.Currency, tradingAccountID string) string {
	if strings.TrimSpace(tradingAccountID) == "" {
		return systemSettlementID(cur)
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(tradingAccountID))
	return fmt.Sprintf("SYSTEM:%s:SETTLEMENT:%d", cur, h.Sum32()%numSettlementBuckets)
}

func (s *PostgresLedgerStore) ensureSettlementBucketTx(ctx context.Context, tx pgx.Tx, cur money.Currency, bucketID string) error {
	if _, ok := s.seededBuckets.Load(bucketID); ok {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO ledger_accounts (id, trading_account_id, owner_user_id, account_type, currency, normal_balance, balance_minor)
		VALUES ($1, 'SYSTEM', 'SYSTEM', 'SYSTEM_SETTLEMENT', $2, 'CREDIT', 0)
		ON CONFLICT (id) DO NOTHING`,
		bucketID, string(cur),
	); err != nil {
		return err
	}
	s.seededBuckets.Store(bucketID, struct{}{})
	return nil
}

// CreateAccount atomically creates USER_AVAILABLE and USER_RESERVED ledger accounts
// and optionally posts an idempotent INITIAL_FUNDING double-entry transaction.
func (s *PostgresLedgerStore) CreateAccount(
	ctx context.Context,
	idempotencyKey, userID, tradingAccountID string,
	currency money.Currency,
	initialFundingMinor int64,
	correlationID string,
) (AccountBalance, error) {
	if !currency.Valid() {
		return AccountBalance{}, apperrors.New(apperrors.CodeInvalidArgument, "unsupported currency")
	}
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(tradingAccountID) == "" {
		return AccountBalance{}, apperrors.New(apperrors.CodeInvalidArgument, "user_id and trading_account_id are required")
	}
	if initialFundingMinor < 0 {
		return AccountBalance{}, apperrors.New(apperrors.CodeInvalidArgument, "initial_funding must not be negative")
	}
	if strings.TrimSpace(idempotencyKey) == "" {
		idempotencyKey = "create-acct:" + tradingAccountID
	}

	availID := availAccountID(tradingAccountID)
	resID := reservedAccountID(tradingAccountID)

	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		for _, acct := range []struct {
			id  string
			typ string
		}{
			{availID, domain.AccountUserAvailable},
			{resID, domain.AccountUserReserved},
		} {
			if _, err := tx.Exec(ctx, `
				INSERT INTO ledger_accounts (id, trading_account_id, owner_user_id, account_type, currency, normal_balance, balance_minor)
				VALUES ($1, $2, $3, $4, $5, 'CREDIT', 0)
				ON CONFLICT (id) DO NOTHING`,
				acct.id, tradingAccountID, userID, acct.typ, string(currency),
			); err != nil {
				return fmt.Errorf("insert ledger account %s: %w", acct.id, err)
			}
		}

		if initialFundingMinor > 0 {
			entries := []domain.EntrySpec{
				{LedgerAccountID: systemCapitalID(currency), EntryType: domain.EntryDebit, AmountMinor: initialFundingMinor, Currency: currency},
				{LedgerAccountID: availID, EntryType: domain.EntryCredit, AmountMinor: initialFundingMinor, Currency: currency},
			}
			_, _, err := s.postBalancedTx(ctx, tx, postTxInput{
				IdempotencyKey:   idempotencyKey,
				TransactionType:  domain.TxInitialFunding,
				ReferenceID:      tradingAccountID,
				TradingAccountID: tradingAccountID,
				CorrelationID:    correlationID,
				ActorID:          "user-service",
				Currency:         currency,
				Description:      "Initial simulated trading allocation",
				Entries:          entries,
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return AccountBalance{}, err
	}

	return s.GetBalance(ctx, tradingAccountID, userID, currency)
}

// ReserveFunds atomically locks user cash and moves funds from USER_AVAILABLE to USER_RESERVED.
func (s *PostgresLedgerStore) ReserveFunds(
	ctx context.Context,
	idempotencyKey, tradingAccountID, ownerUserID, referenceID string,
	amount money.Money,
	expiresAt *time.Time,
	correlationID string,
) (ReservationRecord, error) {
	if strings.TrimSpace(idempotencyKey) == "" || strings.TrimSpace(tradingAccountID) == "" || strings.TrimSpace(ownerUserID) == "" {
		return ReservationRecord{}, apperrors.New(apperrors.CodeInvalidArgument, "idempotency_key, account_id, and owner_user_id are required")
	}
	if amount.MinorUnits <= 0 || !amount.Currency.Valid() {
		return ReservationRecord{}, apperrors.New(apperrors.CodeInvalidArgument, "reservation amount must be positive with valid currency")
	}

	var rec ReservationRecord
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		existing, found, err := s.findReservationByIdempotency(ctx, tx, idempotencyKey)
		if err != nil {
			return err
		}
		if found {
			if err := validateReservationReplay(existing, tradingAccountID, ownerUserID, amount); err != nil {
				return err
			}
			rec = existing
			return nil
		}

		availID := availAccountID(tradingAccountID)
		resID := reservedAccountID(tradingAccountID)
		accounts, err := s.lockAccounts(ctx, tx, []string{availID, resID})
		if err != nil {
			return err
		}
		availAcct, ok := accounts[availID]
		if !ok {
			return apperrors.New(apperrors.CodeNotFound, "trading account not found in ledger")
		}
		if availAcct.OwnerUserID != ownerUserID {
			return apperrors.New(apperrors.CodeForbidden, "account ownership mismatch")
		}
		if availAcct.Currency != string(amount.Currency) {
			return apperrors.New(apperrors.CodeInvalidArgument, "currency mismatch for account")
		}
		if availAcct.Status != "ACTIVE" {
			return apperrors.New(apperrors.CodeConflict, "account is not active")
		}
		if availAcct.BalanceMinor < amount.MinorUnits {
			return apperrors.Wrap(apperrors.CodeConflict, "insufficient available funds", domain.ErrInsufficientFunds)
		}

		reservationID := uuid.NewString()
		if _, err := tx.Exec(ctx, `
			INSERT INTO fund_reservations (
				id, idempotency_key, trading_account_id, owner_user_id, reference_id,
				currency, original_amount_minor, remaining_amount_minor, settled_amount_minor, status, expires_at
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $7, 0, 'ACTIVE', $8)`,
			reservationID, idempotencyKey, tradingAccountID, ownerUserID, referenceID,
			string(amount.Currency), amount.MinorUnits, expiresAt,
		); err != nil {
			return fmt.Errorf("insert fund_reservation: %w", err)
		}

		entries := []domain.EntrySpec{
			{LedgerAccountID: availID, EntryType: domain.EntryDebit, AmountMinor: amount.MinorUnits, Currency: amount.Currency},
			{LedgerAccountID: resID, EntryType: domain.EntryCredit, AmountMinor: amount.MinorUnits, Currency: amount.Currency},
		}
		if _, _, err := s.postBalancedTx(ctx, tx, postTxInput{
			IdempotencyKey:   "res-tx:" + idempotencyKey,
			TransactionType:  domain.TxReservation,
			ReferenceID:      reservationID,
			TradingAccountID: tradingAccountID,
			CorrelationID:    correlationID,
			ActorID:          ownerUserID,
			Currency:         amount.Currency,
			Description:      "Reserve simulated cash for " + referenceID,
			Entries:          entries,
		}); err != nil {
			return err
		}

		rec = ReservationRecord{
			ID:                   reservationID,
			TradingAccountID:     tradingAccountID,
			OwnerUserID:          ownerUserID,
			ReferenceID:          referenceID,
			Currency:             amount.Currency,
			OriginalAmountMinor:  amount.MinorUnits,
			RemainingAmountMinor: amount.MinorUnits,
			SettledAmountMinor:   0,
			Status:               "ACTIVE",
			CreatedAt:            time.Now().UTC(),
		}
		return nil
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			var existing ReservationRecord
			var found bool
			var lookupErr error
			lookupErr = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
				existing, found, lookupErr = s.findReservationByIdempotency(ctx, tx, idempotencyKey)
				return lookupErr
			})
			if lookupErr == nil && found {
				if vErr := validateReservationReplay(existing, tradingAccountID, ownerUserID, amount); vErr != nil {
					return ReservationRecord{}, vErr
				}
				return existing, nil
			}
			return ReservationRecord{}, apperrors.New(apperrors.CodeConflict, "concurrent reservation idempotency conflict")
		}
		return rec, err
	}
	return rec, nil
}

// ReleaseFunds releases all or part of an active reservation back to USER_AVAILABLE.
func (s *PostgresLedgerStore) ReleaseFunds(
	ctx context.Context,
	idempotencyKey, reservationID string,
	releaseMinor int64,
	expire bool,
	correlationID string,
) (ReservationRecord, error) {
	return s.ReleaseFundsWithCurrency(ctx, idempotencyKey, reservationID, releaseMinor, "", expire, correlationID)
}

// ReleaseFundsWithCurrency releases all or part of an active reservation, enforcing expectedCurrency when non-empty.
func (s *PostgresLedgerStore) ReleaseFundsWithCurrency(
	ctx context.Context,
	idempotencyKey, reservationID string,
	releaseMinor int64,
	expectedCurrency money.Currency,
	expire bool,
	correlationID string,
) (ReservationRecord, error) {
	if strings.TrimSpace(idempotencyKey) == "" || strings.TrimSpace(reservationID) == "" {
		return ReservationRecord{}, apperrors.New(apperrors.CodeInvalidArgument, "idempotency_key and reservation_id are required")
	}

	var out ReservationRecord
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		// Idempotency check on transaction key
		var existingTxID string
		err := tx.QueryRow(ctx, `SELECT id FROM ledger_transactions WHERE idempotency_key = $1`, idempotencyKey).Scan(&existingTxID)
		if err == nil {
			loaded, err := s.getReservationTx(ctx, tx, reservationID)
			if err != nil {
				return err
			}
			out = loaded
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		res, err := s.lockReservation(ctx, tx, reservationID)
		if err != nil {
			return err
		}
		if expectedCurrency != "" && res.Currency != expectedCurrency {
			return apperrors.New(apperrors.CodeInvalidArgument, "release currency mismatch")
		}
		if res.Status != "ACTIVE" && res.Status != "PARTIALLY_SETTLED" {
			return apperrors.New(apperrors.CodeConflict, fmt.Sprintf("cannot release reservation in status %s", res.Status))
		}
		if expire && correlationID == "ledger-expiry-sweeper" && (res.Status != "ACTIVE" || res.SettledAmountMinor > 0) {
			return apperrors.New(apperrors.CodeConflict, "reservation is already settling or active with fills; skipping expiry sweep")
		}
		if releaseMinor == 0 {
			releaseMinor = res.RemainingAmountMinor
		}
		if releaseMinor <= 0 {
			return apperrors.New(apperrors.CodeInvalidArgument, "release amount must be positive")
		}
		if releaseMinor > res.RemainingAmountMinor {
			return apperrors.New(apperrors.CodeConflict, "release amount exceeds remaining reserved funds")
		}

		newRemaining := res.RemainingAmountMinor - releaseMinor
		newStatus := res.Status
		if newRemaining == 0 {
			if expire {
				newStatus = "EXPIRED"
			} else {
				newStatus = "RELEASED"
			}
		}

		if _, err := tx.Exec(ctx, `
			UPDATE fund_reservations
			SET remaining_amount_minor = $2, status = $3, updated_at = NOW()
			WHERE id = $1`,
			res.ID, newRemaining, newStatus,
		); err != nil {
			return err
		}

		txType := domain.TxRelease
		if expire {
			txType = domain.TxExpiry
		}

		entries := []domain.EntrySpec{
			{LedgerAccountID: reservedAccountID(res.TradingAccountID), EntryType: domain.EntryDebit, AmountMinor: releaseMinor, Currency: res.Currency},
			{LedgerAccountID: availAccountID(res.TradingAccountID), EntryType: domain.EntryCredit, AmountMinor: releaseMinor, Currency: res.Currency},
		}
		if _, _, err := s.postBalancedTx(ctx, tx, postTxInput{
			IdempotencyKey:   idempotencyKey,
			TransactionType:  txType,
			ReferenceID:      res.ID,
			TradingAccountID: res.TradingAccountID,
			CorrelationID:    correlationID,
			ActorID:          res.OwnerUserID,
			Currency:         res.Currency,
			Description:      "Release reserved simulated funds",
			Entries:          entries,
		}); err != nil {
			return err
		}

		res.RemainingAmountMinor = newRemaining
		res.Status = newStatus
		out = res
		return nil
	})
	return out, err
}

// SettleTrade settles a confirmed instruction against an active or partially settled reservation.
func (s *PostgresLedgerStore) SettleTrade(
	ctx context.Context,
	idempotencyKey, reservationID, referenceID string,
	settlement money.Money,
	correlationID string,
) (SettlementResult, error) {
	if strings.TrimSpace(idempotencyKey) == "" || strings.TrimSpace(reservationID) == "" || settlement.MinorUnits <= 0 {
		return SettlementResult{}, apperrors.New(apperrors.CodeInvalidArgument, "idempotency_key, reservation_id, and positive settlement_amount are required")
	}

	var out SettlementResult
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var existingID, existingTxID string
		var existingAt time.Time
		err := tx.QueryRow(ctx, `
			SELECT id, ledger_transaction_id, created_at
			FROM settlement_records
			WHERE idempotency_key = $1`, idempotencyKey).Scan(&existingID, &existingTxID, &existingAt)
		if err == nil {
			res, err := s.getReservationTx(ctx, tx, reservationID)
			if err != nil {
				return err
			}
			out = SettlementResult{
				SettlementID:           existingID,
				LedgerTransactionID:    existingTxID,
				SettledAt:              existingAt,
				RemainingReservedMinor: res.RemainingAmountMinor,
				Currency:               res.Currency,
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		res, err := s.lockReservation(ctx, tx, reservationID)
		if err != nil {
			return err
		}
		if res.Currency != settlement.Currency {
			return apperrors.New(apperrors.CodeInvalidArgument, "settlement currency mismatch")
		}
		if res.Status != "ACTIVE" && res.Status != "PARTIALLY_SETTLED" {
			return apperrors.New(apperrors.CodeConflict, fmt.Sprintf("cannot settle reservation in status %s", res.Status))
		}
		if settlement.MinorUnits > res.RemainingAmountMinor {
			return apperrors.New(apperrors.CodeConflict, "settlement amount exceeds remaining reservation")
		}

		newRemaining := res.RemainingAmountMinor - settlement.MinorUnits
		newSettled := res.SettledAmountMinor + settlement.MinorUnits
		newStatus := "PARTIALLY_SETTLED"
		if newRemaining == 0 {
			newStatus = "SETTLED"
		}

		if _, err := tx.Exec(ctx, `
			UPDATE fund_reservations
			SET remaining_amount_minor = $2, settled_amount_minor = $3, status = $4, updated_at = NOW()
			WHERE id = $1`,
			res.ID, newRemaining, newSettled, newStatus,
		); err != nil {
			return err
		}

		settleBucket := systemSettlementBucketID(res.Currency, res.TradingAccountID)
		if err := s.ensureSettlementBucketTx(ctx, tx, res.Currency, settleBucket); err != nil {
			return err
		}
		entries := []domain.EntrySpec{
			{LedgerAccountID: reservedAccountID(res.TradingAccountID), EntryType: domain.EntryDebit, AmountMinor: settlement.MinorUnits, Currency: res.Currency},
			{LedgerAccountID: settleBucket, EntryType: domain.EntryCredit, AmountMinor: settlement.MinorUnits, Currency: res.Currency},
		}
		txID, _, err := s.postBalancedTx(ctx, tx, postTxInput{
			IdempotencyKey:   "settle-tx:" + idempotencyKey,
			TransactionType:  domain.TxSettlement,
			ReferenceID:      referenceID,
			TradingAccountID: res.TradingAccountID,
			CorrelationID:    correlationID,
			ActorID:          "ledger-service",
			Currency:         res.Currency,
			Description:      "Settle confirmed instruction " + referenceID,
			Entries:          entries,
		})
		if err != nil {
			return err
		}

		settlementID := uuid.NewString()
		settledAt := time.Now().UTC()
		if _, err := tx.Exec(ctx, `
			INSERT INTO settlement_records (
				id, idempotency_key, reservation_id, trading_account_id, settlement_type,
				ledger_transaction_id, reference_id, amount_minor, currency, created_at
			)
			VALUES ($1, $2, $3, $4, 'RESERVATION_DEBIT', $5, $6, $7, $8, $9)`,
			settlementID, idempotencyKey, res.ID, res.TradingAccountID, txID, referenceID, settlement.MinorUnits, string(res.Currency), settledAt,
		); err != nil {
			return err
		}

		out = SettlementResult{
			SettlementID:           settlementID,
			LedgerTransactionID:    txID,
			SettledAt:              settledAt,
			RemainingReservedMinor: newRemaining,
			Currency:               res.Currency,
		}
		return nil
	})
	return out, err
}

// CreditTradeProceeds idempotently credits cash proceeds from a SELL trade execution
// into the seller's USER_AVAILABLE balance using balanced double-entry accounting against SYSTEM:SETTLEMENT.
func (s *PostgresLedgerStore) CreditTradeProceeds(
	ctx context.Context,
	idempotencyKey, tradingAccountID, ownerUserID, referenceID string,
	proceeds money.Money,
	correlationID string,
) (CreditProceedsResult, error) {
	if strings.TrimSpace(idempotencyKey) == "" || strings.TrimSpace(tradingAccountID) == "" || proceeds.MinorUnits <= 0 {
		return CreditProceedsResult{}, apperrors.New(apperrors.CodeInvalidArgument, "idempotency_key, trading_account_id, and positive proceeds are required")
	}

	var out CreditProceedsResult
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var existingID, existingTxID string
		var existingAt time.Time
		err := tx.QueryRow(ctx, `
			SELECT id, ledger_transaction_id, created_at
			FROM settlement_records
			WHERE idempotency_key = $1`, idempotencyKey).Scan(&existingID, &existingTxID, &existingAt)
		if err == nil {
			var availMinor int64
			_ = tx.QueryRow(ctx, `SELECT balance_minor FROM ledger_accounts WHERE id = $1`, availAccountID(tradingAccountID)).Scan(&availMinor)
			out = CreditProceedsResult{
				SettlementID:        existingID,
				LedgerTransactionID: existingTxID,
				SettledAt:           existingAt,
				AvailableMinor:      availMinor,
				Currency:            proceeds.Currency,
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		acctID := availAccountID(tradingAccountID)
		settleBucket := systemSettlementBucketID(proceeds.Currency, tradingAccountID)
		if err := s.ensureSettlementBucketTx(ctx, tx, proceeds.Currency, settleBucket); err != nil {
			return err
		}
		accounts, err := s.lockAccounts(ctx, tx, []string{settleBucket, acctID})
		if err != nil {
			return err
		}
		availAcct, ok := accounts[acctID]
		if !ok {
			return apperrors.New(apperrors.CodeNotFound, "ledger account not found")
		}
		if ownerUserID != "" && availAcct.OwnerUserID != ownerUserID {
			return apperrors.New(apperrors.CodeForbidden, "account ownership mismatch")
		}
		if money.Currency(availAcct.Currency) != proceeds.Currency {
			return apperrors.New(apperrors.CodeInvalidArgument, "proceeds currency mismatch")
		}
		if availAcct.Status != "ACTIVE" {
			return apperrors.New(apperrors.CodeConflict, "ledger account is not active")
		}

		entries := []domain.EntrySpec{
			{LedgerAccountID: settleBucket, EntryType: domain.EntryDebit, AmountMinor: proceeds.MinorUnits, Currency: proceeds.Currency},
			{LedgerAccountID: availAccountID(tradingAccountID), EntryType: domain.EntryCredit, AmountMinor: proceeds.MinorUnits, Currency: proceeds.Currency},
		}
		txID, _, err := s.postBalancedTx(ctx, tx, postTxInput{
			IdempotencyKey:   "proceeds-tx:" + idempotencyKey,
			TransactionType:  domain.TxSettlement,
			ReferenceID:      referenceID,
			TradingAccountID: tradingAccountID,
			CorrelationID:    correlationID,
			ActorID:          "ledger-service",
			Currency:         proceeds.Currency,
			Description:      "Credit SELL trade proceeds " + referenceID,
			Entries:          entries,
		})
		if err != nil {
			return err
		}

		settlementID := uuid.NewString()
		settledAt := time.Now().UTC()
		if _, err := tx.Exec(ctx, `
			INSERT INTO settlement_records (
				id, idempotency_key, reservation_id, trading_account_id, settlement_type,
				ledger_transaction_id, reference_id, amount_minor, currency, created_at
			)
			VALUES ($1, $2, NULL, $3, 'PROCEEDS_CREDIT', $4, $5, $6, $7, $8)`,
			settlementID, idempotencyKey, tradingAccountID, txID, referenceID, proceeds.MinorUnits, string(proceeds.Currency), settledAt,
		); err != nil {
			return err
		}

		var availMinor int64
		if err := tx.QueryRow(ctx, `SELECT balance_minor FROM ledger_accounts WHERE id = $1`, availAccountID(tradingAccountID)).Scan(&availMinor); err != nil {
			return err
		}

		out = CreditProceedsResult{
			SettlementID:        settlementID,
			LedgerTransactionID: txID,
			SettledAt:           settledAt,
			AvailableMinor:      availMinor,
			Currency:            proceeds.Currency,
		}
		return nil
	})
	return out, err
}

// PostCompensation posts an explicit compensating transaction reversing a posted transaction
// without modifying or deleting any historical ledger rows.
func (s *PostgresLedgerStore) PostCompensation(
	ctx context.Context,
	idempotencyKey, originalTxID, actorID, correlationID, reason string,
) (string, error) {
	if strings.TrimSpace(idempotencyKey) == "" || strings.TrimSpace(originalTxID) == "" {
		return "", apperrors.New(apperrors.CodeInvalidArgument, "idempotency_key and original_tx_id are required")
	}

	var compTxID string
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var txType, curStr, refID string
		err := tx.QueryRow(ctx, `SELECT transaction_type, currency, reference_id FROM ledger_transactions WHERE id = $1`, originalTxID).Scan(&txType, &curStr, &refID)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperrors.New(apperrors.CodeNotFound, "original transaction not found")
		}
		if err != nil {
			return err
		}
		if txType != domain.TxSettlement {
			return apperrors.New(apperrors.CodeConflict, fmt.Sprintf("cannot compensate %s transaction; only SETTLEMENT transactions may be reversed", txType))
		}
		var existingCompID, existingCompKey string
		compErr := tx.QueryRow(ctx, `SELECT id, idempotency_key FROM ledger_transactions WHERE reversed_transaction_id = $1`, originalTxID).Scan(&existingCompID, &existingCompKey)
		if compErr == nil {
			if existingCompKey == idempotencyKey {
				compTxID = existingCompID
				return nil
			}
			return apperrors.New(apperrors.CodeConflict, "original transaction has already been compensated")
		}
		if !errors.Is(compErr, pgx.ErrNoRows) {
			return compErr
		}

		rows, err := tx.Query(ctx, `
			SELECT e.ledger_account_id, a.account_type, COALESCE(a.trading_account_id, ''), e.entry_type, e.amount_minor, e.currency
			FROM ledger_entries e
			JOIN ledger_accounts a ON a.id = e.ledger_account_id
			WHERE e.transaction_id = $1
			ORDER BY e.id ASC`, originalTxID)
		if err != nil {
			return err
		}
		defer rows.Close()

		var reversed []domain.EntrySpec
		auditTradingAcctID := refID
		for rows.Next() {
			var acctID, acctType, tradingAcctID, et, cStr string
			var amt int64
			if err := rows.Scan(&acctID, &acctType, &tradingAcctID, &et, &amt, &cStr); err != nil {
				return err
			}
			if tradingAcctID != "" {
				auditTradingAcctID = tradingAcctID
			}
			inv, err := domain.InvertEntryType(et)
			if err != nil {
				return err
			}
			// Compensating a settlement refunds into the user's available cash account
			// so USER_RESERVED remains strictly synchronized with fund_reservations.
			if txType == domain.TxSettlement && acctType == domain.AccountUserReserved && tradingAcctID != "" {
				acctID = availAccountID(tradingAcctID)
			}
			reversed = append(reversed, domain.EntrySpec{
				LedgerAccountID: acctID,
				EntryType:       inv,
				AmountMinor:     amt,
				Currency:        money.Currency(cStr),
			})
		}
		if err := rows.Err(); err != nil {
			return err
		}

		txID, _, err := s.postBalancedTx(ctx, tx, postTxInput{
			IdempotencyKey:        idempotencyKey,
			TransactionType:       domain.TxCompensation,
			ReferenceID:           refID,
			TradingAccountID:      auditTradingAcctID,
			CorrelationID:         correlationID,
			ActorID:               actorID,
			Currency:              money.Currency(curStr),
			Description:           "Compensating reversal: " + reason,
			ReversedTransactionID: &originalTxID,
			Entries:               reversed,
		})
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return apperrors.New(apperrors.CodeConflict, "original transaction has already been compensated")
			}
			return err
		}
		compTxID = txID
		return nil
	})
	return compTxID, err
}

// GetReservation fetches a reservation by ID.
func (s *PostgresLedgerStore) GetReservation(ctx context.Context, reservationID string) (ReservationRecord, error) {
	var res ReservationRecord
	var curStr string
	err := s.pool.QueryRow(ctx, `
		SELECT id, trading_account_id, owner_user_id, reference_id, currency,
		       original_amount_minor, remaining_amount_minor, settled_amount_minor, status, created_at
		FROM fund_reservations
		WHERE id = $1`, reservationID).Scan(
		&res.ID, &res.TradingAccountID, &res.OwnerUserID, &res.ReferenceID, &curStr,
		&res.OriginalAmountMinor, &res.RemainingAmountMinor, &res.SettledAmountMinor, &res.Status, &res.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReservationRecord{}, apperrors.New(apperrors.CodeNotFound, "reservation not found")
	}
	res.Currency = money.Currency(curStr)
	return res, err
}

// GetBalance fetches user-scoped available, reserved, and total cash balances.
func (s *PostgresLedgerStore) GetBalance(ctx context.Context, tradingAccountID, ownerUserID string, currency money.Currency) (AccountBalance, error) {
	if strings.TrimSpace(ownerUserID) == "" {
		return AccountBalance{}, apperrors.New(apperrors.CodeUnauthorized, "owner_user_id is required")
	}

	rows, err := s.pool.Query(ctx, `
		SELECT trading_account_id, owner_user_id, account_type, currency, balance_minor, status
		FROM ledger_accounts
		WHERE owner_user_id = $1
		  AND ($2 = '' OR trading_account_id = $2)
		  AND ($3 = '' OR currency = $3)
		  AND account_type IN ('USER_AVAILABLE', 'USER_RESERVED')`,
		ownerUserID, tradingAccountID, string(currency),
	)
	if err != nil {
		return AccountBalance{}, err
	}
	defer rows.Close()

	var out AccountBalance
	var found bool
	for rows.Next() {
		var acctID, userID, acctType, curStr, status string
		var bal int64
		if err := rows.Scan(&acctID, &userID, &acctType, &curStr, &bal, &status); err != nil {
			return AccountBalance{}, err
		}
		found = true
		out.TradingAccountID = acctID
		out.OwnerUserID = userID
		out.Currency = money.Currency(curStr)
		out.Status = status
		switch acctType {
		case domain.AccountUserAvailable:
			out.AvailableMinor = bal
		case domain.AccountUserReserved:
			out.ReservedMinor = bal
		}
	}
	if err := rows.Err(); err != nil {
		return AccountBalance{}, err
	}
	if !found {
		return AccountBalance{}, apperrors.New(apperrors.CodeNotFound, "ledger account not found")
	}

	availMoney, err := money.New(out.AvailableMinor, out.Currency)
	if err != nil {
		return AccountBalance{}, err
	}
	resMoney, err := money.New(out.ReservedMinor, out.Currency)
	if err != nil {
		return AccountBalance{}, err
	}
	totalMoney, err := availMoney.Add(resMoney)
	if err != nil {
		return AccountBalance{}, err
	}
	out.TotalMinor = totalMoney.MinorUnits
	return out, nil
}

// ListUserBalances returns all trading account balances owned by ownerUserID.
func (s *PostgresLedgerStore) ListUserBalances(ctx context.Context, ownerUserID string) ([]AccountBalance, error) {
	if strings.TrimSpace(ownerUserID) == "" {
		return nil, apperrors.New(apperrors.CodeUnauthorized, "owner_user_id is required")
	}

	rows, err := s.pool.Query(ctx, `
		SELECT trading_account_id, account_type, currency, balance_minor, status
		FROM ledger_accounts
		WHERE owner_user_id = $1 AND account_type IN ('USER_AVAILABLE', 'USER_RESERVED')
		ORDER BY currency ASC, trading_account_id ASC`, ownerUserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	byAcct := make(map[string]*AccountBalance)
	order := make([]string, 0)
	for rows.Next() {
		var acctID, acctType, curStr, status string
		var bal int64
		if err := rows.Scan(&acctID, &acctType, &curStr, &bal, &status); err != nil {
			return nil, err
		}
		item, ok := byAcct[acctID]
		if !ok {
			item = &AccountBalance{
				TradingAccountID: acctID,
				OwnerUserID:      ownerUserID,
				Currency:         money.Currency(curStr),
				Status:           status,
			}
			byAcct[acctID] = item
			order = append(order, acctID)
		}
		if acctType == domain.AccountUserAvailable {
			item.AvailableMinor = bal
		} else {
			item.ReservedMinor = bal
		}
		item.TotalMinor = item.AvailableMinor + item.ReservedMinor
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]AccountBalance, 0, len(order))
	for _, id := range order {
		out = append(out, *byAcct[id])
	}
	return out, nil
}

// Reconcile audits double-entry balance invariants, materialized account balances,
// and reservation consistency, persisting an immutable reconciliation_runs report.
func (s *PostgresLedgerStore) Reconcile(ctx context.Context) (ReconciliationReport, error) {
	report := ReconciliationReport{
		RunID:  uuid.NewString(),
		Status: "CLEAN",
	}

	snapTx, err := s.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return report, err
	}
	defer func() { _ = snapTx.Rollback(ctx) }()

	// 1. Check every transaction sums debits == credits
	txRows, err := snapTx.Query(ctx, `
		SELECT t.id,
		       COALESCE(SUM(CASE WHEN e.entry_type = 'DEBIT' THEN e.amount_minor ELSE 0 END), 0) AS debits,
		       COALESCE(SUM(CASE WHEN e.entry_type = 'CREDIT' THEN e.amount_minor ELSE 0 END), 0) AS credits
		FROM ledger_transactions t
		LEFT JOIN ledger_entries e ON e.transaction_id = t.id
		GROUP BY t.id`)
	if err != nil {
		return report, err
	}
	for txRows.Next() {
		var txID string
		var debits, credits int64
		if err := txRows.Scan(&txID, &debits, &credits); err != nil {
			txRows.Close()
			return report, err
		}
		report.CheckedTransactions++
		if debits == 0 || debits != credits {
			report.DiscrepancyCount++
			report.Details = append(report.Details, fmt.Sprintf("unbalanced tx %s: debits=%d credits=%d", txID, debits, credits))
		}
	}
	txRows.Close()

	// 2. Check materialized ledger_accounts.balance_minor equals sum of entries
	acctRows, err := snapTx.Query(ctx, `
		SELECT a.id, a.normal_balance, a.balance_minor,
		       COALESCE(SUM(CASE WHEN e.entry_type = 'DEBIT' THEN e.amount_minor ELSE 0 END), 0) AS debits,
		       COALESCE(SUM(CASE WHEN e.entry_type = 'CREDIT' THEN e.amount_minor ELSE 0 END), 0) AS credits
		FROM ledger_accounts a
		LEFT JOIN ledger_entries e ON e.ledger_account_id = a.id
		GROUP BY a.id, a.normal_balance, a.balance_minor`)
	if err != nil {
		return report, err
	}
	for acctRows.Next() {
		var acctID, normal string
		var matBal, debits, credits int64
		if err := acctRows.Scan(&acctID, &normal, &matBal, &debits, &credits); err != nil {
			acctRows.Close()
			return report, err
		}
		report.CheckedAccounts++
		derived := credits - debits
		if normal == domain.NormalDebit {
			derived = debits - credits
		}
		if matBal != derived {
			report.DiscrepancyCount++
			report.Details = append(report.Details, fmt.Sprintf("account %s balance mismatch: materialized=%d derived=%d", acctID, matBal, derived))
		}
	}
	acctRows.Close()

	// 3. Check active/partially-settled reservations match USER_RESERVED balances
	resRows, err := snapTx.Query(ctx, `
		SELECT a.trading_account_id, a.balance_minor,
		       COALESCE((
		           SELECT SUM(r.remaining_amount_minor)
		           FROM fund_reservations r
		           WHERE r.trading_account_id = a.trading_account_id
		             AND r.status IN ('ACTIVE', 'PARTIALLY_SETTLED')
		       ), 0) AS active_reserved
		FROM ledger_accounts a
		WHERE a.account_type = 'USER_RESERVED'`)
	if err != nil {
		return report, err
	}
	for resRows.Next() {
		var acctID string
		var acctReserved, sumReserved int64
		if err := resRows.Scan(&acctID, &acctReserved, &sumReserved); err != nil {
			resRows.Close()
			return report, err
		}
		if acctReserved != sumReserved {
			report.DiscrepancyCount++
			report.Details = append(report.Details, fmt.Sprintf("reservation mismatch for %s: ledger=%d reservations=%d", acctID, acctReserved, sumReserved))
		}
	}
	resRows.Close()
	if err := snapTx.Commit(ctx); err != nil {
		return report, err
	}

	if report.DiscrepancyCount > 0 {
		report.Status = "DISCREPANCY_FOUND"
	}

	rawReport, _ := json.Marshal(map[string]any{"details": report.Details})
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO reconciliation_runs (id, status, checked_transactions, checked_accounts, discrepancy_count, report)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		report.RunID, report.Status, report.CheckedTransactions, report.CheckedAccounts, report.DiscrepancyCount, rawReport,
	); err != nil {
		return report, err
	}
	return report, nil
}

type postTxInput struct {
	IdempotencyKey        string
	TransactionType       string
	ReferenceID           string
	TradingAccountID      string
	CorrelationID         string
	ActorID               string
	Currency              money.Currency
	Description           string
	ReversedTransactionID *string
	Entries               []domain.EntrySpec
}

type lockedAccount struct {
	ID            string
	OwnerUserID   string
	AccountType   string
	Currency      string
	NormalBalance string
	BalanceMinor  int64
	Status        string
}

func (s *PostgresLedgerStore) postBalancedTx(ctx context.Context, tx pgx.Tx, in postTxInput) (string, bool, error) {
	if err := domain.ValidateBalancedEntries(in.Currency, in.Entries); err != nil {
		return "", false, apperrors.Wrap(apperrors.CodeInvalidArgument, err.Error(), err)
	}

	var existingID string
	err := tx.QueryRow(ctx, `SELECT id FROM ledger_transactions WHERE idempotency_key = $1`, in.IdempotencyKey).Scan(&existingID)
	if err == nil {
		return existingID, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", false, err
	}

	acctSet := make(map[string]struct{}, len(in.Entries))
	for _, e := range in.Entries {
		acctSet[e.LedgerAccountID] = struct{}{}
	}
	acctIDs := make([]string, 0, len(acctSet))
	for id := range acctSet {
		acctIDs = append(acctIDs, id)
	}
	accounts, err := s.lockAccounts(ctx, tx, acctIDs)
	if err != nil {
		return "", false, err
	}

	txID := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO ledger_transactions (
			id, idempotency_key, transaction_type, reference_id, correlation_id,
			actor_id, currency, status, description, reversed_transaction_id
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'POSTED', $8, $9)`,
		txID, in.IdempotencyKey, in.TransactionType, in.ReferenceID, in.CorrelationID,
		in.ActorID, string(in.Currency), in.Description, in.ReversedTransactionID,
	); err != nil {
		return "", false, fmt.Errorf("insert ledger_transaction: %w", err)
	}

	var totalAmount int64
	for _, e := range in.Entries {
		acct, ok := accounts[e.LedgerAccountID]
		if !ok {
			return "", false, apperrors.New(apperrors.CodeNotFound, fmt.Sprintf("ledger account %q not found", e.LedgerAccountID))
		}
		if acct.Currency != string(in.Currency) {
			return "", false, apperrors.New(apperrors.CodeInvalidArgument, "ledger account currency mismatch")
		}
		delta, err := domain.BalanceDelta(acct.NormalBalance, e.EntryType, e.AmountMinor)
		if err != nil {
			return "", false, err
		}
		newBal := acct.BalanceMinor + delta
		if (acct.AccountType == domain.AccountUserAvailable || acct.AccountType == domain.AccountUserReserved) && newBal < 0 {
			return "", false, apperrors.Wrap(apperrors.CodeConflict, "insufficient balance", domain.ErrInsufficientFunds)
		}
		acct.BalanceMinor = newBal
		accounts[e.LedgerAccountID] = acct

		if _, err := tx.Exec(ctx, `
			INSERT INTO ledger_entries (id, transaction_id, ledger_account_id, entry_type, amount_minor, currency)
			VALUES ($1, $2, $3, $4, $5, $6)`,
			uuid.NewString(), txID, e.LedgerAccountID, e.EntryType, e.AmountMinor, string(e.Currency),
		); err != nil {
			return "", false, fmt.Errorf("insert ledger_entry: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE ledger_accounts SET balance_minor = $2, updated_at = NOW() WHERE id = $1`,
			e.LedgerAccountID, newBal,
		); err != nil {
			return "", false, fmt.Errorf("update ledger_account %s: %w", e.LedgerAccountID, err)
		}
		if e.EntryType == domain.EntryDebit {
			totalAmount += e.AmountMinor
		}
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO ledger_audit (id, transaction_id, trading_account_id, operation_type, amount_minor, currency, correlation_id, actor_id, reference_id, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'POSTED')`,
		uuid.NewString(), txID, in.TradingAccountID, in.TransactionType, totalAmount, string(in.Currency), in.CorrelationID, in.ActorID, in.ReferenceID,
	); err != nil {
		return "", false, fmt.Errorf("insert ledger_audit: %w", err)
	}

	if in.TradingAccountID != "" && in.TradingAccountID != "SYSTEM" {
		var ownerID string
		var availBal, resBal int64
		_ = tx.QueryRow(ctx, `SELECT owner_user_id, balance_minor FROM ledger_accounts WHERE id = $1`, availAccountID(in.TradingAccountID)).Scan(&ownerID, &availBal)
		_ = tx.QueryRow(ctx, `SELECT balance_minor FROM ledger_accounts WHERE id = $1`, reservedAccountID(in.TradingAccountID)).Scan(&resBal)

		if ownerID != "" {
			if err := s.insertLedgerOutboxTx(ctx, tx, "trading.account.updated", ownerID, "account.updated", in.TradingAccountID, in.CorrelationID, txID, map[string]any{
				"user_id":            ownerID,
				"trading_account_id": in.TradingAccountID,
				"currency":           string(in.Currency),
				"available_minor":    availBal,
				"reserved_minor":     resBal,
				"total_minor":        availBal + resBal,
				"available":          (money.Money{MinorUnits: availBal, Currency: in.Currency}).DecimalString(),
				"reserved":           (money.Money{MinorUnits: resBal, Currency: in.Currency}).DecimalString(),
				"total":              (money.Money{MinorUnits: availBal + resBal, Currency: in.Currency}).DecimalString(),
				"transaction_id":     txID,
				"transaction_type":   in.TransactionType,
				"reference_id":       in.ReferenceID,
			}); err != nil {
				return "", false, err
			}
			if err := s.insertLedgerOutboxTx(ctx, tx, "system.audit.events", in.TradingAccountID, "ledger.transaction.posted", txID, in.CorrelationID, in.ReferenceID, map[string]any{
				"service":            "ledger-service",
				"user_id":            ownerID,
				"trading_account_id": in.TradingAccountID,
				"transaction_id":     txID,
				"transaction_type":   in.TransactionType,
				"amount_minor":       totalAmount,
				"currency":           string(in.Currency),
				"reference_id":       in.ReferenceID,
				"description":        in.Description,
			}); err != nil {
				return "", false, err
			}
		}
	}

	return txID, false, nil
}

func (s *PostgresLedgerStore) insertLedgerOutboxTx(
	ctx context.Context,
	tx pgx.Tx,
	topic, partKey, eventType, aggID, corrID, causID string,
	payload any,
) error {
	env, err := events.NewEnvelope(eventType, "v1", aggID, corrID, causID, "ledger-service", payload)
	if err != nil {
		return fmt.Errorf("build ledger outbox envelope: %w", err)
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return fmt.Errorf("marshal ledger outbox envelope: %w", err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO ledger_outbox (id, event_id, topic, partition_key, event_type, aggregate_id, payload, status, next_attempt_at, created_at)
		-- clock_timestamp(), not NOW(): rows of one transaction must keep their emission order for the FIFO relay.
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'PENDING', NOW(), clock_timestamp())`,
		uuid.NewString(), env.EventID, topic, partKey, eventType, aggID, raw,
	)
	if err != nil {
		return fmt.Errorf("insert ledger_outbox: %w", err)
	}
	return nil
}

// PublishPendingOutbox publishes up to batchSize pending ledger_outbox events via shared pkg/outbox.
func (s *PostgresLedgerStore) PublishPendingOutbox(ctx context.Context, producer *kafka.Producer, batchSize int) (int, error) {
	r, err := outbox.NewRelay(s.pool, outbox.Config{Table: "ledger_outbox"})
	if err != nil {
		return 0, err
	}
	return r.PublishPending(ctx, producer, batchSize)
}

// RunOutboxRelay polls ledger_outbox periodically until ctx is cancelled.
func (s *PostgresLedgerStore) RunOutboxRelay(ctx context.Context, producer *kafka.Producer, interval time.Duration, log *slog.Logger) {
	r, err := outbox.NewRelay(s.pool, outbox.Config{Table: "ledger_outbox"})
	if err != nil {
		return
	}
	r.Run(ctx, producer, interval, log)
}

// lockAccounts acquires row-level FOR UPDATE locks in sorted ID order to prevent deadlocks.
func (s *PostgresLedgerStore) lockAccounts(ctx context.Context, tx pgx.Tx, ids []string) (map[string]lockedAccount, error) {
	sorted := make([]string, len(ids))
	copy(sorted, ids)
	sort.Strings(sorted)

	out := make(map[string]lockedAccount, len(sorted))
	for _, id := range sorted {
		var a lockedAccount
		err := tx.QueryRow(ctx, `
			SELECT id, owner_user_id, account_type, currency, normal_balance, balance_minor, status
			FROM ledger_accounts
			WHERE id = $1
			FOR UPDATE`, id).Scan(
			&a.ID, &a.OwnerUserID, &a.AccountType, &a.Currency, &a.NormalBalance, &a.BalanceMinor, &a.Status,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("lock ledger_account %s: %w", id, err)
		}
		out[id] = a
	}
	return out, nil
}

func (s *PostgresLedgerStore) findReservationByIdempotency(ctx context.Context, tx pgx.Tx, key string) (ReservationRecord, bool, error) {
	var res ReservationRecord
	var curStr string
	err := tx.QueryRow(ctx, `
		SELECT id, trading_account_id, owner_user_id, reference_id, currency,
		       original_amount_minor, remaining_amount_minor, settled_amount_minor, status, created_at
		FROM fund_reservations
		WHERE idempotency_key = $1`, key).Scan(
		&res.ID, &res.TradingAccountID, &res.OwnerUserID, &res.ReferenceID, &curStr,
		&res.OriginalAmountMinor, &res.RemainingAmountMinor, &res.SettledAmountMinor, &res.Status, &res.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReservationRecord{}, false, nil
	}
	if err != nil {
		return ReservationRecord{}, false, err
	}
	res.Currency = money.Currency(curStr)
	return res, true, nil
}

func (s *PostgresLedgerStore) lockReservation(ctx context.Context, tx pgx.Tx, id string) (ReservationRecord, error) {
	var res ReservationRecord
	var curStr string
	err := tx.QueryRow(ctx, `
		SELECT id, trading_account_id, owner_user_id, reference_id, currency,
		       original_amount_minor, remaining_amount_minor, settled_amount_minor, status, created_at
		FROM fund_reservations
		WHERE id = $1
		FOR UPDATE`, id).Scan(
		&res.ID, &res.TradingAccountID, &res.OwnerUserID, &res.ReferenceID, &curStr,
		&res.OriginalAmountMinor, &res.RemainingAmountMinor, &res.SettledAmountMinor, &res.Status, &res.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReservationRecord{}, apperrors.New(apperrors.CodeNotFound, "reservation not found")
	}
	res.Currency = money.Currency(curStr)
	return res, err
}

func (s *PostgresLedgerStore) getReservationTx(ctx context.Context, tx pgx.Tx, id string) (ReservationRecord, error) {
	var res ReservationRecord
	var curStr string
	err := tx.QueryRow(ctx, `
		SELECT id, trading_account_id, owner_user_id, reference_id, currency,
		       original_amount_minor, remaining_amount_minor, settled_amount_minor, status, created_at
		FROM fund_reservations
		WHERE id = $1`, id).Scan(
		&res.ID, &res.TradingAccountID, &res.OwnerUserID, &res.ReferenceID, &curStr,
		&res.OriginalAmountMinor, &res.RemainingAmountMinor, &res.SettledAmountMinor, &res.Status, &res.CreatedAt,
	)
	res.Currency = money.Currency(curStr)
	return res, err
}

func validateReservationReplay(existing ReservationRecord, tradingAccountID, ownerUserID string, amount money.Money) error {
	if existing.TradingAccountID != tradingAccountID ||
		existing.OwnerUserID != ownerUserID ||
		existing.Currency != amount.Currency ||
		existing.OriginalAmountMinor != amount.MinorUnits {
		return apperrors.New(apperrors.CodeConflict, "idempotency_key reused with different fund reservation parameters")
	}
	if existing.Status != "ACTIVE" {
		return apperrors.New(apperrors.CodeConflict, fmt.Sprintf("cannot reuse reservation %s in status %s", existing.ID, existing.Status))
	}
	return nil
}

// ExpireDueReservations sweeps ACTIVE unsettled fund reservations past expires_at (with a 30s grace window
// against in-flight matching fills) and returns funds to USER_AVAILABLE.
func (s *PostgresLedgerStore) ExpireDueReservations(ctx context.Context, batchSize int) (int, error) {
	if batchSize <= 0 {
		batchSize = 50
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id
		FROM fund_reservations
		WHERE status = 'ACTIVE'
		  AND expires_at IS NOT NULL
		  AND expires_at <= NOW() - INTERVAL '30 seconds'
		  AND settled_amount_minor = 0
		ORDER BY expires_at ASC
		LIMIT $1`, batchSize)
	if err != nil {
		return 0, err
	}
	var candidateIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		candidateIDs = append(candidateIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	expired := 0
	var lastErr error
	for _, id := range candidateIDs {
		if _, err := s.ReleaseFunds(ctx, "auto-expire:"+id, id, 0, true, "ledger-expiry-sweeper"); err != nil {
			var appErr *apperrors.AppError
			if errors.As(err, &appErr) && appErr.Code == apperrors.CodeConflict {
				continue
			}
			lastErr = err
			continue
		}
		expired++
	}
	return expired, lastErr
}

// RunExpirySweeper periodically expires overdue fund reservations until ctx is cancelled.
func (s *PostgresLedgerStore) RunExpirySweeper(ctx context.Context, interval time.Duration, log *slog.Logger) {
	if interval <= 0 {
		interval = 10 * time.Second
	}
	if log == nil {
		log = slog.Default()
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sweepCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_, err := s.ExpireDueReservations(sweepCtx, 50)
			cancel()
			if err != nil && ctx.Err() == nil {
				log.Warn("ledger expiry sweeper error", "error", err)
			}
		}
	}
}

// Package store implements authoritative PostgreSQL persistence for portfolio positions,
// idempotent trade settlements, historical snapshots, transactional outbox, and reconciliation.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"tickr/apps/trading-platform/portfolio-service/internal/domain"
	"tickr/pkg/database"
	apperrors "tickr/pkg/errors"
	"tickr/pkg/events"
	"tickr/pkg/kafka"
	"tickr/pkg/money"
	"tickr/pkg/outbox"
)

// TradeLeg describes one user-side settlement leg extracted from a matching TradeRecord.
type TradeLeg struct {
	TradeID       string
	Side          string // BUY or SELL
	OrderID       string
	UserID        string
	AccountID     string
	InstrumentID  string
	ExchangeID    string
	Symbol        string
	Currency      string
	ReservationID string
	Quantity      int64
	PriceMinor    int64
	NotionalMinor int64
	EventID       string
	CorrelationID string
	ExecutedAt    time.Time
}

// SettlementStatusRow records durable per-leg settlement state in trade_settlements.
type SettlementStatusRow struct {
	ID                  string
	TradeID             string
	Side                string
	Status              string
	LedgerSettlementID  string
	LedgerTransactionID string
	RealizedPnLMinor    int64
	Attempts            int
	LastError           string
	SettledAt           *time.Time
}

// OrderState summarizes an order row needed for BUY surplus reservation checks.
type OrderState struct {
	OrderID                 string
	UserID                  string
	AccountID               string
	Side                    string
	Currency                string
	Status                  string
	Quantity                int64
	FilledQuantity          int64
	RemainingQuantity       int64
	ReservationID           string
	ReservedAmountMinor     int64
	CumulativeNotionalMinor int64
}

// TradeView is a user-scoped trade execution enriched with settlement status.
type TradeView struct {
	TradeID             string
	OrderID             string
	UserID              string
	AccountID           string
	InstrumentID        string
	ExchangeID          string
	Symbol              string
	Currency            string
	Side                string
	Quantity            int64
	PriceMinor          int64
	NotionalMinor       int64
	RealizedPnLMinor    int64
	CounterpartyType    string
	LiquidityRole       string
	SettlementStatus    string
	LedgerTransactionID string
	ExecutedAt          time.Time
	SettledAt           *time.Time
}

// SnapshotRecord stores a point-in-time valuation snapshot for one account & currency.
type SnapshotRecord struct {
	ID                  string
	UserID              string
	AccountID           string
	Currency            money.Currency
	CashAvailableMinor  int64
	CashReservedMinor   int64
	CashTotalMinor      int64
	HoldingsMarketMinor int64
	TotalEquityMinor    int64
	RealizedPnLMinor    int64
	UnrealizedPnLMinor  int64
	CapturedAt          time.Time
}

// UserAccountInfo identifies a trading account belonging to a user.
type UserAccountInfo struct {
	AccountID string
	UserID    string
	Currency  money.Currency
}

// PendingTradeRow identifies a persisted execution from trades requiring settlement/recovery.
type PendingTradeRow struct {
	TradeID           string
	InstrumentID      string
	ExchangeID        string
	Symbol            string
	Currency          string
	PriceMinor        int64
	Quantity          int64
	BuyOrderID        string
	SellOrderID       string
	BuyerUserID       string
	SellerUserID      string
	BuyerAccountID    string
	SellerAccountID   string
	BuyReservationID  string
	SellReservationID string
	CorrelationID     string
	ExecutedAt        time.Time
}

// ReconciliationReport summarizes portfolio/trade/position consistency checks.
type ReconciliationReport struct {
	RunID            string
	Status           string
	CheckedTrades    int64
	CheckedPositions int64
	CheckedOrders    int64
	DiscrepancyCount int64
	RepairedCount    int64
	Details          []string
}

// PostgresStore owns authoritative portfolio, settlement, snapshot, and outbox persistence in tickr_trading.
type PostgresStore struct {
	pool *pgxpool.Pool
}

// NewPostgresStore creates a PostgresStore backed by pool.
func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

// GetAvailableShares returns authoritative total and reserved shares for accountID + instrumentID.
func (s *PostgresStore) GetAvailableShares(ctx context.Context, accountID, instrumentID string) (totalQty int64, reservedQty int64, err error) {
	err = s.pool.QueryRow(ctx, `
		SELECT total_quantity, reserved_quantity
		FROM positions
		WHERE account_id = $1 AND instrument_id = $2`,
		accountID, instrumentID,
	).Scan(&totalQty, &reservedQty)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, nil
	}
	return totalQty, reservedQty, err
}

// ReserveSecurities atomically reserves qty shares inside positions + security_reservations.
func (s *PostgresStore) ReserveSecurities(
	ctx context.Context,
	idempotencyKey, accountID, userID, instrumentID, orderID string,
	qty int64,
) (string, error) {
	if qty <= 0 {
		return "", apperrors.New(apperrors.CodeInvalidArgument, "security reservation quantity must be positive")
	}
	var resID string
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var existingID string
		err := tx.QueryRow(ctx, `SELECT id FROM security_reservations WHERE idempotency_key = $1`, idempotencyKey).Scan(&existingID)
		if err == nil {
			resID = existingID
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		var totalQty, reservedQty int64
		err = tx.QueryRow(ctx, `
			SELECT total_quantity, reserved_quantity
			FROM positions
			WHERE account_id = $1 AND instrument_id = $2
			FOR UPDATE`, accountID, instrumentID,
		).Scan(&totalQty, &reservedQty)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperrors.New(apperrors.CodeConflict, "insufficient securities available to sell")
		}
		if err != nil {
			return err
		}
		if totalQty-reservedQty < qty {
			return apperrors.New(apperrors.CodeConflict, "insufficient unreserved securities available to sell")
		}

		if _, err := tx.Exec(ctx, `
			UPDATE positions
			SET reserved_quantity = reserved_quantity + $3, updated_at = NOW()
			WHERE account_id = $1 AND instrument_id = $2`,
			accountID, instrumentID, qty,
		); err != nil {
			return err
		}

		resID = uuid.NewString()
		_, err = tx.Exec(ctx, `
			INSERT INTO security_reservations (
				id, idempotency_key, account_id, user_id, instrument_id, reference_id,
				original_quantity, remaining_quantity, settled_quantity, status
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $7, 0, 'ACTIVE')`,
			resID, idempotencyKey, accountID, userID, instrumentID, orderID, qty,
		)
		return err
	})
	return resID, err
}

// ReleaseSecurities releases unused or cancelled reserved share quantities back to available holdings,
// acquiring positions FOR UPDATE before security_reservations FOR UPDATE consistently with FinalizeSellSettlement.
func (s *PostgresStore) ReleaseSecurities(ctx context.Context, reservationID string, qty int64, expire bool) error {
	return s.ReleaseSecuritiesWithIdempotency(ctx, "", reservationID, qty, expire)
}

// ReleaseSecuritiesWithIdempotency releases reserved share quantities idempotently when idempotencyKey is non-empty.
// The idempotency record is written in processed_events inside the same transaction as the release so partial failures roll back.
func (s *PostgresStore) ReleaseSecuritiesWithIdempotency(ctx context.Context, idempotencyKey, reservationID string, qty int64, expire bool) error {
	if strings.TrimSpace(reservationID) == "" {
		return nil
	}
	idempKey := strings.TrimSpace(idempotencyKey)
	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if idempKey != "" {
			tag, err := tx.Exec(ctx, `
				INSERT INTO processed_events (consumer_group, event_id, topic, event_type, aggregate_id)
				VALUES ('portfolio-sec-release-v1', $1, 'order.release', 'securities.release', $2)
				ON CONFLICT (consumer_group, event_id) DO NOTHING`,
				idempKey, reservationID,
			)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return nil
			}
		}

		var acctID, instID, initStatus string
		err := tx.QueryRow(ctx, `
			SELECT account_id, instrument_id, status
			FROM security_reservations
			WHERE id = $1`, reservationID,
		).Scan(&acctID, &instID, &initStatus)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if initStatus == "RELEASED" || initStatus == "EXPIRED" || initStatus == "SETTLED" {
			return nil
		}

		var dummy int64
		if err := tx.QueryRow(ctx, `
			SELECT reserved_quantity FROM positions
			WHERE account_id = $1 AND instrument_id = $2
			FOR UPDATE`, acctID, instID,
		).Scan(&dummy); err != nil {
			return err
		}

		var remQty, settledQty int64
		var status string
		if err := tx.QueryRow(ctx, `
			SELECT remaining_quantity, settled_quantity, status
			FROM security_reservations
			WHERE id = $1
			FOR UPDATE`, reservationID,
		).Scan(&remQty, &settledQty, &status); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		if remQty == 0 || status == "RELEASED" || status == "EXPIRED" || status == "SETTLED" {
			return nil
		}

		releaseAmt := qty
		if releaseAmt <= 0 || releaseAmt > remQty {
			releaseAmt = remQty
		}

		if _, err := tx.Exec(ctx, `
			UPDATE positions
			SET reserved_quantity = GREATEST(0, reserved_quantity - $3), updated_at = NOW()
			WHERE account_id = $1 AND instrument_id = $2`,
			acctID, instID, releaseAmt,
		); err != nil {
			return err
		}

		newRem := remQty - releaseAmt
		newStatus := status
		if newRem == 0 {
			if expire {
				newStatus = "EXPIRED"
			} else if settledQty > 0 {
				newStatus = "PARTIALLY_SETTLED"
			} else {
				newStatus = "RELEASED"
			}
		}
		_, err = tx.Exec(ctx, `
			UPDATE security_reservations
			SET remaining_quantity = $2, status = $3, updated_at = NOW()
			WHERE id = $1`,
			reservationID, newRem, newStatus,
		)
		return err
	})
}

// Pool exposes the underlying pool for operational checks cleanly.
func (s *PostgresStore) Pool() *pgxpool.Pool {
	return s.pool
}

// LookupSettlement returns durable status for a single (trade_id, side) leg if recorded.
func (s *PostgresStore) LookupSettlement(ctx context.Context, tradeID, side string) (SettlementStatusRow, bool, error) {
	var row SettlementStatusRow
	err := s.pool.QueryRow(ctx, `
		SELECT id, trade_id, side, status, ledger_settlement_id, ledger_transaction_id,
		       realized_pnl_minor, attempts, last_error, settled_at
		FROM trade_settlements
		WHERE trade_id = $1 AND side = $2`, tradeID, side).Scan(
		&row.ID, &row.TradeID, &row.Side, &row.Status, &row.LedgerSettlementID,
		&row.LedgerTransactionID, &row.RealizedPnLMinor, &row.Attempts, &row.LastError, &row.SettledAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return SettlementStatusRow{}, false, nil
	}
	if err != nil {
		return SettlementStatusRow{}, false, err
	}
	return row, true, nil
}

// IsEventProcessed checks consumer_group + event_id deduplication in processed_events.
func (s *PostgresStore) IsEventProcessed(ctx context.Context, group, eventID string) (bool, error) {
	if eventID == "" {
		return false, nil
	}
	var exists int
	err := s.pool.QueryRow(ctx, `SELECT 1 FROM processed_events WHERE consumer_group = $1 AND event_id = $2`, group, eventID).Scan(&exists)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// RecordProcessedEvent records an event ID in processed_events idempotently.
func (s *PostgresStore) RecordProcessedEvent(ctx context.Context, group, eventID, topic, eventType, aggID string) error {
	if eventID == "" {
		return nil
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO processed_events (consumer_group, event_id, topic, event_type, aggregate_id)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (consumer_group, event_id) DO NOTHING`,
		group, eventID, topic, eventType, aggID,
	)
	return err
}

// FinalizeBuySettlement atomically inserts/updates positions, marks trade_settlements SETTLED,
// records deduplication state, and writes trading.positions.updated + system.audit.events outbox rows.
func (s *PostgresStore) FinalizeBuySettlement(
	ctx context.Context,
	leg TradeLeg,
	ledgerSettlementID, ledgerTxID string,
) (domain.Position, error) {
	var outPos domain.Position
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		alreadySettled, err := s.lockAndClaimSettlementTx(ctx, tx, leg)
		if err != nil {
			return err
		}
		if alreadySettled {
			pos, pErr := loadPositionTx(ctx, tx, leg.AccountID, leg.InstrumentID)
			if pErr == nil {
				outPos = pos
			}
			return nil
		}

		pos, err := loadOrInitPositionForUpdateTx(ctx, tx, leg)
		if err != nil {
			return err
		}
		nextPos, err := domain.ApplyBuyFill(pos, leg.Quantity, leg.PriceMinor)
		if err != nil {
			return err
		}
		nextPos.UpdatedAt = time.Now().UTC()
		if err := upsertPositionTx(ctx, tx, nextPos); err != nil {
			return err
		}

		if err := markSettlementSettledTx(ctx, tx, leg.TradeID, leg.Side, ledgerSettlementID, ledgerTxID, 0); err != nil {
			return err
		}

		if err := s.enqueuePositionAndAuditOutboxTx(ctx, tx, nextPos, leg, ledgerTxID, 0); err != nil {
			return err
		}
		outPos = nextPos
		return nil
	})
	return outPos, err
}

// PrepareSellSettlement atomically verifies and debits the seller's position + security_reservation
// BEFORE crediting cash proceeds in ledger-service, recording intermediate status POSITION_DEBITED.
// Returns (true, nil) if the SELL leg is already SETTLED.
func (s *PostgresStore) PrepareSellSettlement(ctx context.Context, leg TradeLeg) (bool, error) {
	var alreadySettled bool
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		status, _, err := s.lockAndClaimSettlementStatusTx(ctx, tx, leg)
		if err != nil {
			return err
		}
		if status == "SETTLED" {
			alreadySettled = true
			return nil
		}
		if status == "POSITION_DEBITED" {
			return nil
		}

		pos, err := loadPositionForUpdateTx(ctx, tx, leg.AccountID, leg.InstrumentID)
		if err != nil {
			return err
		}
		if pos.TotalCostMinor == 0 && pos.TotalQuantity > 0 && pos.AvgCostMinor > 0 {
			pos.TotalCostMinor = pos.TotalQuantity * pos.AvgCostMinor
		}

		nextPos, delta, err := domain.ApplySellFill(pos, leg.Quantity, leg.PriceMinor)
		if err != nil {
			return err
		}
		nextPos.UpdatedAt = time.Now().UTC()
		if err := upsertPositionTx(ctx, tx, nextPos); err != nil {
			return err
		}

		if leg.ReservationID != "" {
			if err := consumeSecurityReservationTx(ctx, tx, leg.ReservationID, leg.Quantity); err != nil {
				return err
			}
		}

		_, err = tx.Exec(ctx, `
			UPDATE trade_settlements
			SET status = 'POSITION_DEBITED',
			    realized_pnl_minor = $3,
			    attempts = attempts + 1,
			    last_error = ''
			WHERE trade_id = $1 AND side = $2`,
			leg.TradeID, leg.Side, delta,
		)
		return err
	})
	return alreadySettled, err
}

// FinalizeSellSettlement atomically transitions a prepared (or pending) SELL settlement to SETTLED
// and emits trading.positions.updated + system.audit.events outbox rows.
func (s *PostgresStore) FinalizeSellSettlement(
	ctx context.Context,
	leg TradeLeg,
	ledgerSettlementID, ledgerTxID string,
) (domain.Position, int64, error) {
	var outPos domain.Position
	var realizedDelta int64
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		status, storedPnL, err := s.lockAndClaimSettlementStatusTx(ctx, tx, leg)
		if err != nil {
			return err
		}
		if status == "SETTLED" {
			pos, pErr := loadPositionTx(ctx, tx, leg.AccountID, leg.InstrumentID)
			if pErr == nil {
				outPos = pos
			}
			realizedDelta = storedPnL
			return nil
		}

		var nextPos domain.Position
		delta := storedPnL
		if status == "POSITION_DEBITED" {
			pos, pErr := loadPositionTx(ctx, tx, leg.AccountID, leg.InstrumentID)
			if pErr != nil {
				return pErr
			}
			nextPos = pos
		} else {
			pos, pErr := loadPositionForUpdateTx(ctx, tx, leg.AccountID, leg.InstrumentID)
			if pErr != nil {
				return pErr
			}
			if pos.TotalCostMinor == 0 && pos.TotalQuantity > 0 && pos.AvgCostMinor > 0 {
				pos.TotalCostMinor = pos.TotalQuantity * pos.AvgCostMinor
			}

			nextPos, delta, err = domain.ApplySellFill(pos, leg.Quantity, leg.PriceMinor)
			if err != nil {
				return err
			}
			nextPos.UpdatedAt = time.Now().UTC()
			if err := upsertPositionTx(ctx, tx, nextPos); err != nil {
				return err
			}

			if leg.ReservationID != "" {
				if err := consumeSecurityReservationTx(ctx, tx, leg.ReservationID, leg.Quantity); err != nil {
					return err
				}
			}
		}

		if err := markSettlementSettledTx(ctx, tx, leg.TradeID, leg.Side, ledgerSettlementID, ledgerTxID, delta); err != nil {
			return err
		}

		if err := s.enqueuePositionAndAuditOutboxTx(ctx, tx, nextPos, leg, ledgerTxID, delta); err != nil {
			return err
		}
		outPos = nextPos
		realizedDelta = delta
		return nil
	})
	return outPos, realizedDelta, err
}

// MarkSettlementFailed records durable failure details and emits a CRITICAL risk alert outbox record.
func (s *PostgresStore) MarkSettlementFailed(ctx context.Context, leg TradeLeg, cause error) error {
	msg := "settlement error"
	if cause != nil {
		msg = cause.Error()
	}
	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO trade_settlements (
				id, trade_id, side, order_id, user_id, account_id, instrument_id,
				exchange_id, symbol, currency, reservation_id, quantity, price_minor, notional_minor,
				status, attempts, last_error
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, 'FAILED', 1, $15)
			ON CONFLICT (trade_id, side) DO UPDATE
			SET status = CASE WHEN trade_settlements.status IN ('SETTLED', 'POSITION_DEBITED') THEN trade_settlements.status ELSE 'FAILED' END,
			    attempts = trade_settlements.attempts + 1,
			    last_error = $15`,
			uuid.NewString(), leg.TradeID, leg.Side, leg.OrderID, leg.UserID, leg.AccountID, leg.InstrumentID,
			leg.ExchangeID, leg.Symbol, leg.Currency, leg.ReservationID, leg.Quantity, leg.PriceMinor, leg.NotionalMinor, msg,
		); err != nil {
			return err
		}
		return insertPortfolioOutboxTx(ctx, tx, "trading.risk.alerts", leg.UserID, "risk.settlement.failed", leg.TradeID, leg.CorrelationID, leg.OrderID, map[string]any{
			"user_id":       leg.UserID,
			"account_id":    leg.AccountID,
			"trade_id":      leg.TradeID,
			"order_id":      leg.OrderID,
			"instrument_id": leg.InstrumentID,
			"side":          leg.Side,
			"notional":      (money.Money{MinorUnits: leg.NotionalMinor, Currency: money.Currency(leg.Currency)}).DecimalString(),
			"severity":      "CRITICAL",
			"reason":        msg,
		})
	})
}

// LookupOrderState loads the order's current persisted status, reservation, and execution totals.
func (s *PostgresStore) LookupOrderState(ctx context.Context, orderID string) (OrderState, error) {
	var o OrderState
	err := s.pool.QueryRow(ctx, `
		SELECT id, user_id, account_id, side, currency, status, quantity, filled_quantity,
		       remaining_quantity, reservation_id, reserved_amount_minor, cumulative_notional_minor
		FROM orders
		WHERE id = $1`, orderID).Scan(
		&o.OrderID, &o.UserID, &o.AccountID, &o.Side, &o.Currency, &o.Status, &o.Quantity,
		&o.FilledQuantity, &o.RemainingQuantity, &o.ReservationID, &o.ReservedAmountMinor, &o.CumulativeNotionalMinor,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return OrderState{}, apperrors.New(apperrors.CodeNotFound, "order not found")
	}
	return o, err
}

// ListUserAccounts returns trading accounts owned by userID (or all active accounts when userID is empty or "*").
func (s *PostgresStore) ListUserAccounts(ctx context.Context, userID, currencyFilter string) ([]UserAccountInfo, error) {
	q := `SELECT id, user_id, currency FROM trading_accounts WHERE status = 'ACTIVE'`
	args := []any{}
	if userID != "" && userID != "*" {
		args = append(args, userID)
		q += fmt.Sprintf(" AND user_id = $%d", len(args))
	}
	if currencyFilter != "" {
		args = append(args, strings.ToUpper(strings.TrimSpace(currencyFilter)))
		q += fmt.Sprintf(" AND currency = $%d", len(args))
	}
	q += " ORDER BY user_id ASC, currency ASC"
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UserAccountInfo
	for rows.Next() {
		var a UserAccountInfo
		var cur string
		if err := rows.Scan(&a.AccountID, &a.UserID, &cur); err != nil {
			return nil, err
		}
		a.Currency = money.Currency(cur)
		out = append(out, a)
	}
	return out, rows.Err()
}

// ListPositions returns settled holdings for userID ordered by symbol.
func (s *PostgresStore) ListPositions(ctx context.Context, userID, currency string, includeZero bool) ([]domain.Position, error) {
	q := `
		SELECT account_id, user_id, instrument_id, exchange_id, symbol, currency,
		       total_quantity, reserved_quantity, avg_cost_minor, total_cost_minor, realized_pnl_minor, updated_at
		FROM positions
		WHERE user_id = $1`
	args := []any{userID}
	if currency != "" {
		args = append(args, strings.ToUpper(strings.TrimSpace(currency)))
		q += fmt.Sprintf(" AND currency = $%d", len(args))
	}
	if !includeZero {
		q += " AND total_quantity > 0"
	}
	q += " ORDER BY exchange_id ASC, symbol ASC"

	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.Position
	for rows.Next() {
		var p domain.Position
		if err := rows.Scan(
			&p.AccountID, &p.UserID, &p.InstrumentID, &p.ExchangeID, &p.Symbol, &p.Currency,
			&p.TotalQuantity, &p.ReservedQuantity, &p.AvgCostMinor, &p.TotalCostMinor, &p.RealizedPnLMinor, &p.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if p.TotalCostMinor == 0 && p.TotalQuantity > 0 && p.AvgCostMinor > 0 {
			p.TotalCostMinor = p.TotalQuantity * p.AvgCostMinor
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListUserTrades returns user-scoped trade executions ordered newest first alongside settlement metadata.
func (s *PostgresStore) ListUserTrades(ctx context.Context, userID, instrumentID string, limit, offset int) ([]TradeView, int, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}

	baseCTE := `
		WITH user_legs AS (
			SELECT t.trade_id, t.buy_order_id AS order_id, t.buyer_user_id AS user_id, t.buyer_account_id AS account_id,
			       t.instrument_id, t.exchange_id, t.symbol, t.currency, 'BUY'::text AS side,
			       t.quantity, t.price_minor, (t.quantity * t.price_minor) AS notional_minor,
			       t.counterparty_type, t.liquidity_role, t.executed_at, t.match_sequence
			FROM trades t
			WHERE t.buyer_user_id = $1
			UNION ALL
			SELECT t.trade_id, t.sell_order_id AS order_id, t.seller_user_id AS user_id, t.seller_account_id AS account_id,
			       t.instrument_id, t.exchange_id, t.symbol, t.currency, 'SELL'::text AS side,
			       t.quantity, t.price_minor, (t.quantity * t.price_minor) AS notional_minor,
			       t.counterparty_type, t.liquidity_role, t.executed_at, t.match_sequence
			FROM trades t
			WHERE t.seller_user_id = $1
		)
	`
	filter := ""
	args := []any{userID}
	if instrumentID != "" {
		args = append(args, instrumentID)
		filter = fmt.Sprintf(" WHERE ul.instrument_id = $%d", len(args))
	}

	var total int
	if err := s.pool.QueryRow(ctx, baseCTE+`SELECT COUNT(*) FROM user_legs ul`+filter, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	args = append(args, limit, offset)
	query := baseCTE + fmt.Sprintf(`
		SELECT ul.trade_id, ul.order_id, ul.user_id, ul.account_id, ul.instrument_id, ul.exchange_id,
		       ul.symbol, ul.currency, ul.side, ul.quantity, ul.price_minor, ul.notional_minor,
		       COALESCE(ts.realized_pnl_minor, 0), ul.counterparty_type, ul.liquidity_role,
		       COALESCE(ts.status, 'PENDING'), COALESCE(ts.ledger_transaction_id, ''), ul.executed_at, ts.settled_at
		FROM user_legs ul
		LEFT JOIN trade_settlements ts ON ts.trade_id = ul.trade_id AND ts.side = ul.side
		%s
		ORDER BY ul.executed_at DESC, ul.match_sequence DESC
		LIMIT $%d OFFSET $%d`, filter, len(args)-1, len(args))

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var out []TradeView
	for rows.Next() {
		var tv TradeView
		if err := rows.Scan(
			&tv.TradeID, &tv.OrderID, &tv.UserID, &tv.AccountID, &tv.InstrumentID, &tv.ExchangeID,
			&tv.Symbol, &tv.Currency, &tv.Side, &tv.Quantity, &tv.PriceMinor, &tv.NotionalMinor,
			&tv.RealizedPnLMinor, &tv.CounterpartyType, &tv.LiquidityRole, &tv.SettlementStatus,
			&tv.LedgerTransactionID, &tv.ExecutedAt, &tv.SettledAt,
		); err != nil {
			return nil, 0, err
		}
		out = append(out, tv)
	}
	return out, total, rows.Err()
}

// SaveSnapshot persists a durable valuation snapshot into portfolio_snapshots.
func (s *PostgresStore) SaveSnapshot(ctx context.Context, summary domain.AccountSummary, positions []domain.PositionValuation) (SnapshotRecord, error) {
	rawPos, err := json.Marshal(positions)
	if err != nil {
		return SnapshotRecord{}, err
	}
	rec := SnapshotRecord{
		ID:                  uuid.NewString(),
		UserID:              summary.UserID,
		AccountID:           summary.AccountID,
		Currency:            summary.Currency,
		CashAvailableMinor:  summary.CashAvailableMinor,
		CashReservedMinor:   summary.CashReservedMinor,
		CashTotalMinor:      summary.CashTotalMinor,
		HoldingsMarketMinor: summary.HoldingsMarketMinor,
		TotalEquityMinor:    summary.TotalEquityMinor,
		RealizedPnLMinor:    summary.RealizedPnLMinor,
		UnrealizedPnLMinor:  summary.UnrealizedPnLMinor,
		CapturedAt:          time.Now().UTC(),
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO portfolio_snapshots (
			id, user_id, account_id, currency, cash_available_minor, cash_reserved_minor, cash_total_minor,
			holdings_market_minor, total_equity_minor, realized_pnl_minor, unrealized_pnl_minor, positions_snapshot, captured_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		rec.ID, rec.UserID, rec.AccountID, string(rec.Currency), rec.CashAvailableMinor, rec.CashReservedMinor,
		rec.CashTotalMinor, rec.HoldingsMarketMinor, rec.TotalEquityMinor, rec.RealizedPnLMinor,
		rec.UnrealizedPnLMinor, rawPos, rec.CapturedAt,
	); err != nil {
		return SnapshotRecord{}, err
	}
	return rec, nil
}

// ListSnapshots retrieves recent portfolio_snapshots ordered chronologically.
func (s *PostgresStore) ListSnapshots(ctx context.Context, userID, currency string, limit int) ([]SnapshotRecord, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `
		SELECT id, user_id, account_id, currency, cash_available_minor, cash_reserved_minor, cash_total_minor,
		       holdings_market_minor, total_equity_minor, realized_pnl_minor, unrealized_pnl_minor, captured_at
		FROM portfolio_snapshots
		WHERE user_id = $1`
	args := []any{userID}
	if currency != "" {
		args = append(args, strings.ToUpper(strings.TrimSpace(currency)))
		q += fmt.Sprintf(" AND currency = $%d", len(args))
	}
	args = append(args, limit)
	q += fmt.Sprintf(" ORDER BY captured_at DESC LIMIT $%d", len(args))

	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []SnapshotRecord
	for rows.Next() {
		var r SnapshotRecord
		var cur string
		if err := rows.Scan(
			&r.ID, &r.UserID, &r.AccountID, &cur, &r.CashAvailableMinor, &r.CashReservedMinor,
			&r.CashTotalMinor, &r.HoldingsMarketMinor, &r.TotalEquityMinor, &r.RealizedPnLMinor,
			&r.UnrealizedPnLMinor, &r.CapturedAt,
		); err != nil {
			return nil, err
		}
		r.Currency = money.Currency(cur)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListUnsettledTrades lists persisted trades where at least one user leg has not reached SETTLED status.
func (s *PostgresStore) ListUnsettledTrades(ctx context.Context, userID string, limit int) ([]PendingTradeRow, error) {
	if limit <= 0 {
		limit = 200
	}
	q := `
		SELECT t.trade_id, t.instrument_id, t.exchange_id, t.symbol, t.currency, t.price_minor, t.quantity,
		       t.buy_order_id, t.sell_order_id, t.buyer_user_id, t.seller_user_id, t.buyer_account_id,
		       t.seller_account_id, t.buy_reservation_id, t.sell_reservation_id, t.correlation_id, t.executed_at
		FROM trades t
		WHERE (
			(t.buyer_user_id <> '' AND NOT EXISTS (
				SELECT 1 FROM trade_settlements ts WHERE ts.trade_id = t.trade_id AND ts.side = 'BUY' AND ts.status = 'SETTLED'
			))
			OR
			(t.seller_user_id <> '' AND NOT EXISTS (
				SELECT 1 FROM trade_settlements ts WHERE ts.trade_id = t.trade_id AND ts.side = 'SELL' AND ts.status = 'SETTLED'
			))
		)`
	args := []any{}
	if userID != "" {
		args = append(args, userID)
		q += fmt.Sprintf(" AND (t.buyer_user_id = $%d OR t.seller_user_id = $%d)", len(args), len(args))
	}
	args = append(args, limit)
	q += fmt.Sprintf(" ORDER BY t.executed_at ASC, t.match_sequence ASC LIMIT $%d", len(args))

	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []PendingTradeRow
	for rows.Next() {
		var r PendingTradeRow
		if err := rows.Scan(
			&r.TradeID, &r.InstrumentID, &r.ExchangeID, &r.Symbol, &r.Currency, &r.PriceMinor, &r.Quantity,
			&r.BuyOrderID, &r.SellOrderID, &r.BuyerUserID, &r.SellerUserID, &r.BuyerAccountID,
			&r.SellerAccountID, &r.BuyReservationID, &r.SellReservationID, &r.CorrelationID, &r.ExecutedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RecordDeadLetter inserts an auditable deadletter record in PostgreSQL.
func (s *PostgresStore) RecordDeadLetter(ctx context.Context, transport, sourceName, eventID, aggID, errMsg string, raw []byte) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO deadletter_records (id, transport, source_name, event_id, aggregate_id, error_message, raw_payload, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'PENDING')`,
		uuid.NewString(), transport, sourceName, eventID, aggID, errMsg, string(raw),
	)
	return err
}

// CheckConsistency inspects trades vs trade_settlements, security_reservations vs positions.reserved_quantity,
// and records an audit report in portfolio_reconciliations.
func (s *PostgresStore) CheckConsistency(ctx context.Context, userID string, repairedCount int64) (ReconciliationReport, error) {
	rep := ReconciliationReport{
		RunID:         uuid.NewString(),
		Status:        "CLEAN",
		RepairedCount: repairedCount,
	}

	var tradeFilter string
	args := []any{}
	if userID != "" {
		args = append(args, userID)
		tradeFilter = " WHERE (buyer_user_id = $1 OR seller_user_id = $1)"
	}
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM trades`+tradeFilter, args...).Scan(&rep.CheckedTrades); err != nil {
		return rep, err
	}

	unsettled, err := s.ListUnsettledTrades(ctx, userID, 500)
	if err != nil {
		return rep, err
	}
	for _, u := range unsettled {
		rep.DiscrepancyCount++
		rep.Details = append(rep.Details, fmt.Sprintf("unsettled trade %s (%s qty=%d)", u.TradeID, u.InstrumentID, u.Quantity))
	}

	posArgs := []any{}
	posWhere := ""
	if userID != "" {
		posArgs = append(posArgs, userID)
		posWhere = " WHERE p.user_id = $1"
	}
	rows, err := s.pool.Query(ctx, `
		SELECT p.account_id, p.instrument_id, p.total_quantity, p.reserved_quantity,
		       COALESCE((
		           SELECT SUM(sr.remaining_quantity)
		           FROM security_reservations sr
		           WHERE sr.account_id = p.account_id AND sr.instrument_id = p.instrument_id
		             AND sr.status IN ('ACTIVE', 'PARTIALLY_SETTLED')
		       ), 0) AS active_sec_res
		FROM positions p`+posWhere, posArgs...)
	if err != nil {
		return rep, err
	}
	for rows.Next() {
		var acctID, instID string
		var totQty, resQty, sumSec int64
		if err := rows.Scan(&acctID, &instID, &totQty, &resQty, &sumSec); err != nil {
			rows.Close()
			return rep, err
		}
		rep.CheckedPositions++
		if resQty > totQty {
			rep.DiscrepancyCount++
			rep.Details = append(rep.Details, fmt.Sprintf("position %s/%s reserved (%d) > total (%d)", acctID, instID, resQty, totQty))
		}
		if resQty != sumSec {
			rep.DiscrepancyCount++
			rep.Details = append(rep.Details, fmt.Sprintf("position %s/%s reserved (%d) != security_reservations (%d)", acctID, instID, resQty, sumSec))
		}
	}
	rows.Close()

	ordWhere := ""
	if userID != "" {
		ordWhere = " WHERE user_id = $1"
	}
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM orders`+ordWhere, posArgs...).Scan(&rep.CheckedOrders); err != nil {
		return rep, err
	}

	if rep.DiscrepancyCount > 0 {
		rep.Status = "DISCREPANCY_FOUND"
	} else if repairedCount > 0 {
		rep.Status = "REPAIRED"
	}

	rawRep, _ := json.Marshal(map[string]any{"user_id": userID, "details": rep.Details})
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO portfolio_reconciliations (
			id, status, checked_trades, checked_positions, checked_orders, discrepancy_count, repaired_count, report
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		rep.RunID, rep.Status, rep.CheckedTrades, rep.CheckedPositions, rep.CheckedOrders, rep.DiscrepancyCount, rep.RepairedCount, rawRep,
	); err != nil {
		return rep, err
	}
	return rep, nil
}

// PublishPendingOutbox publishes up to batchSize pending portfolio_outbox rows via shared pkg/outbox.
func (s *PostgresStore) PublishPendingOutbox(ctx context.Context, producer *kafka.Producer, batchSize int) (int, error) {
	r, err := outbox.NewRelay(s.pool, outbox.Config{Table: "portfolio_outbox"})
	if err != nil {
		return 0, err
	}
	return r.PublishPending(ctx, producer, batchSize)
}

// RunOutboxRelay polls portfolio_outbox until ctx is cancelled.
func (s *PostgresStore) RunOutboxRelay(ctx context.Context, producer *kafka.Producer, interval time.Duration, log *slog.Logger) {
	r, err := outbox.NewRelay(s.pool, outbox.Config{Table: "portfolio_outbox"})
	if err != nil {
		return
	}
	r.Run(ctx, producer, interval, log)
}

func (s *PostgresStore) lockAndClaimSettlementTx(ctx context.Context, tx pgx.Tx, leg TradeLeg) (bool, error) {
	status, _, err := s.lockAndClaimSettlementStatusTx(ctx, tx, leg)
	return status == "SETTLED", err
}

func (s *PostgresStore) lockAndClaimSettlementStatusTx(ctx context.Context, tx pgx.Tx, leg TradeLeg) (string, int64, error) {
	if _, err := tx.Exec(ctx, `
		INSERT INTO trade_settlements (
			id, trade_id, side, order_id, user_id, account_id, instrument_id,
			exchange_id, symbol, currency, reservation_id, quantity, price_minor, notional_minor,
			status, attempts
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, 'PENDING', 0)
		ON CONFLICT (trade_id, side) DO NOTHING`,
		uuid.NewString(), leg.TradeID, leg.Side, leg.OrderID, leg.UserID, leg.AccountID, leg.InstrumentID,
		leg.ExchangeID, leg.Symbol, leg.Currency, leg.ReservationID, leg.Quantity, leg.PriceMinor, leg.NotionalMinor,
	); err != nil {
		return "", 0, err
	}
	var status string
	var realizedPnL int64
	if err := tx.QueryRow(ctx, `
		SELECT status, realized_pnl_minor FROM trade_settlements WHERE trade_id = $1 AND side = $2 FOR UPDATE`,
		leg.TradeID, leg.Side,
	).Scan(&status, &realizedPnL); err != nil {
		return "", 0, err
	}
	return status, realizedPnL, nil
}

func loadPositionTx(ctx context.Context, tx pgx.Tx, acctID, instID string) (domain.Position, error) {
	var p domain.Position
	err := tx.QueryRow(ctx, `
		SELECT account_id, user_id, instrument_id, exchange_id, symbol, currency,
		       total_quantity, reserved_quantity, avg_cost_minor, total_cost_minor, realized_pnl_minor, updated_at
		FROM positions WHERE account_id = $1 AND instrument_id = $2`, acctID, instID).Scan(
		&p.AccountID, &p.UserID, &p.InstrumentID, &p.ExchangeID, &p.Symbol, &p.Currency,
		&p.TotalQuantity, &p.ReservedQuantity, &p.AvgCostMinor, &p.TotalCostMinor, &p.RealizedPnLMinor, &p.UpdatedAt,
	)
	return p, err
}

func loadPositionForUpdateTx(ctx context.Context, tx pgx.Tx, acctID, instID string) (domain.Position, error) {
	var p domain.Position
	err := tx.QueryRow(ctx, `
		SELECT account_id, user_id, instrument_id, exchange_id, symbol, currency,
		       total_quantity, reserved_quantity, avg_cost_minor, total_cost_minor, realized_pnl_minor, updated_at
		FROM positions WHERE account_id = $1 AND instrument_id = $2 FOR UPDATE`, acctID, instID).Scan(
		&p.AccountID, &p.UserID, &p.InstrumentID, &p.ExchangeID, &p.Symbol, &p.Currency,
		&p.TotalQuantity, &p.ReservedQuantity, &p.AvgCostMinor, &p.TotalCostMinor, &p.RealizedPnLMinor, &p.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, apperrors.New(apperrors.CodeNotFound, "position not found for sell settlement")
	}
	return p, err
}

func loadOrInitPositionForUpdateTx(ctx context.Context, tx pgx.Tx, leg TradeLeg) (domain.Position, error) {
	// FOR UPDATE locks nothing when the row does not exist yet, so two concurrent first fills would
	// both start from zero and the later upsert would erase the earlier one. Create the row first.
	if _, err := tx.Exec(ctx, `
		INSERT INTO positions (account_id, user_id, instrument_id, exchange_id, symbol, currency)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (account_id, instrument_id) DO NOTHING`,
		leg.AccountID, leg.UserID, leg.InstrumentID, leg.ExchangeID, leg.Symbol, leg.Currency,
	); err != nil {
		return domain.Position{}, err
	}
	return loadPositionForUpdateTx(ctx, tx, leg.AccountID, leg.InstrumentID)
}

func upsertPositionTx(ctx context.Context, tx pgx.Tx, p domain.Position) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO positions (
			account_id, user_id, instrument_id, exchange_id, symbol, currency,
			total_quantity, reserved_quantity, avg_cost_minor, total_cost_minor, realized_pnl_minor, updated_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		ON CONFLICT (account_id, instrument_id) DO UPDATE
		SET total_quantity = EXCLUDED.total_quantity,
		    reserved_quantity = EXCLUDED.reserved_quantity,
		    avg_cost_minor = EXCLUDED.avg_cost_minor,
		    total_cost_minor = EXCLUDED.total_cost_minor,
		    realized_pnl_minor = EXCLUDED.realized_pnl_minor,
		    updated_at = EXCLUDED.updated_at`,
		p.AccountID, p.UserID, p.InstrumentID, p.ExchangeID, p.Symbol, p.Currency,
		p.TotalQuantity, p.ReservedQuantity, p.AvgCostMinor, p.TotalCostMinor, p.RealizedPnLMinor, p.UpdatedAt,
	)
	return err
}

func consumeSecurityReservationTx(ctx context.Context, tx pgx.Tx, resID string, qty int64) error {
	var remQty, settledQty int64
	err := tx.QueryRow(ctx, `
		SELECT remaining_quantity, settled_quantity
		FROM security_reservations
		WHERE id = $1
		FOR UPDATE`, resID).Scan(&remQty, &settledQty)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	consume := min(remQty, qty)
	newRem := remQty - consume
	newSettled := settledQty + consume
	status := "PARTIALLY_SETTLED"
	if newRem == 0 {
		status = "SETTLED"
	}
	_, err = tx.Exec(ctx, `
		UPDATE security_reservations
		SET remaining_quantity = $2, settled_quantity = $3, status = $4, updated_at = NOW()
		WHERE id = $1`,
		resID, newRem, newSettled, status,
	)
	return err
}

func markSettlementSettledTx(ctx context.Context, tx pgx.Tx, tradeID, side, ledgerSettlementID, ledgerTxID string, realizedDelta int64) error {
	_, err := tx.Exec(ctx, `
		UPDATE trade_settlements
		SET status = 'SETTLED',
		    ledger_settlement_id = $3,
		    ledger_transaction_id = $4,
		    realized_pnl_minor = $5,
		    attempts = attempts + 1,
		    last_error = '',
		    settled_at = NOW()
		WHERE trade_id = $1 AND side = $2`,
		tradeID, side, ledgerSettlementID, ledgerTxID, realizedDelta,
	)
	return err
}

func (s *PostgresStore) enqueuePositionAndAuditOutboxTx(ctx context.Context, tx pgx.Tx, pos domain.Position, leg TradeLeg, ledgerTxID string, realizedDelta int64) error {
	cur := money.Currency(pos.Currency)
	if err := insertPortfolioOutboxTx(ctx, tx, "trading.positions.updated", pos.UserID, "position.updated", pos.InstrumentID, leg.CorrelationID, leg.TradeID, map[string]any{
		"user_id":            pos.UserID,
		"account_id":         pos.AccountID,
		"instrument_id":      pos.InstrumentID,
		"exchange_id":        pos.ExchangeID,
		"symbol":             pos.Symbol,
		"currency":           pos.Currency,
		"total_quantity":     pos.TotalQuantity,
		"reserved_quantity":  pos.ReservedQuantity,
		"available_quantity": max(0, pos.TotalQuantity-pos.ReservedQuantity),
		"avg_cost_minor":     pos.AvgCostMinor,
		"avg_cost":           (money.Money{MinorUnits: pos.AvgCostMinor, Currency: cur}).DecimalString(),
		"total_cost_minor":   pos.TotalCostMinor,
		"realized_pnl_minor": pos.RealizedPnLMinor,
		"realized_pnl":       (money.Money{MinorUnits: pos.RealizedPnLMinor, Currency: cur}).DecimalString(),
		"trade_id":           leg.TradeID,
		"side":               leg.Side,
		"realized_delta":     realizedDelta,
	}); err != nil {
		return err
	}
	return insertPortfolioOutboxTx(ctx, tx, "system.audit.events", pos.UserID, "portfolio.trade.settled", leg.TradeID, leg.CorrelationID, leg.OrderID, map[string]any{
		"service":               "portfolio-service",
		"user_id":               pos.UserID,
		"account_id":            pos.AccountID,
		"trade_id":              leg.TradeID,
		"order_id":              leg.OrderID,
		"side":                  leg.Side,
		"instrument_id":         pos.InstrumentID,
		"quantity":              leg.Quantity,
		"notional_minor":        leg.NotionalMinor,
		"ledger_transaction_id": ledgerTxID,
	})
}

func insertPortfolioOutboxTx(ctx context.Context, tx pgx.Tx, topic, partKey, eventType, aggID, corrID, causID string, payload any) error {
	env, err := events.NewEnvelope(eventType, "v1", aggID, corrID, causID, "portfolio-service", payload)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO portfolio_outbox (id, event_id, topic, partition_key, event_type, aggregate_id, payload, status, next_attempt_at, created_at)
		-- clock_timestamp(), not NOW(): rows of one transaction must keep their emission order for the FIFO relay.
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'PENDING', NOW(), clock_timestamp())`,
		uuid.NewString(), env.EventID, topic, partKey, env.EventType, env.AggregateID, raw,
	)
	return err
}

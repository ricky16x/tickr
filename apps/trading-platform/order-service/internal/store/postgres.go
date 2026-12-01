// Package store implements authoritative PostgreSQL persistence for orders, order_events,
// idempotency records, securities holdings/reservations, and the transactional outbox in tickr_trading.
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
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"tickr/apps/trading-platform/order-service/internal/domain"
	"tickr/apps/trading-platform/order-service/internal/risk"
	"tickr/pkg/database"
	apperrors "tickr/pkg/errors"
	"tickr/pkg/events"
	"tickr/pkg/kafka"
)

const (
	TopicOrdersAccepted  = "trading.orders.accepted"
	TopicOrdersUpdated   = "trading.orders.updated"
	TopicOrdersCancelled = "trading.orders.cancelled"
)

// IdempotencyRecord reflects the deduplication lookup result for an order submission.
type IdempotencyRecord struct {
	State           string // NEW | COMPLETED | IN_PROGRESS | CONFLICT | FAILED
	OrderID         string
	ResponseStatus  int
	ResponsePayload []byte
}

// ListOrdersFilter defines user-scoped filtering and pagination for GET /api/v1/orders.
type ListOrdersFilter struct {
	UserID     string
	AccountID  string
	ExchangeID string
	Symbol     string
	Status     string
	Limit      int
	Offset     int
}

// PostgresOrderStore owns order lifecycle tables in tickr_trading.
type PostgresOrderStore struct {
	pool *pgxpool.Pool
}

// NewPostgresOrderStore creates a PostgresOrderStore backed by pool.
func NewPostgresOrderStore(pool *pgxpool.Pool) *PostgresOrderStore {
	return &PostgresOrderStore{pool: pool}
}

// FindTradingAccount verifies ownership and status of accountID (or resolves the user's ACTIVE account for currency).
func (s *PostgresOrderStore) FindTradingAccount(ctx context.Context, userID, accountID, currency string) (risk.AccountInfo, error) {
	var out risk.AccountInfo
	var err error
	if strings.TrimSpace(accountID) != "" {
		err = s.pool.QueryRow(ctx, `
			SELECT id, user_id, currency, status
			FROM trading_accounts
			WHERE id = $1`, strings.TrimSpace(accountID),
		).Scan(&out.ID, &out.UserID, &out.Currency, &out.Status)
	} else {
		err = s.pool.QueryRow(ctx, `
			SELECT id, user_id, currency, status
			FROM trading_accounts
			WHERE user_id = $1 AND currency = $2
			ORDER BY created_at ASC
			LIMIT 1`, userID, strings.ToUpper(strings.TrimSpace(currency)),
		).Scan(&out.ID, &out.UserID, &out.Currency, &out.Status)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return risk.AccountInfo{}, apperrors.New(apperrors.CodeNotFound, "trading account not found")
	}
	if err != nil {
		return risk.AccountInfo{}, err
	}
	return out, nil
}

// GetAvailableShares returns total and currently reserved shares for accountID + instrumentID.
func (s *PostgresOrderStore) GetAvailableShares(ctx context.Context, accountID, instrumentID string) (totalQty int64, reservedQty int64, err error) {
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
func (s *PostgresOrderStore) ReserveSecurities(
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

// ReleaseSecurities releases unused or cancelled reserved share quantities back to available holdings.
func (s *PostgresOrderStore) ReleaseSecurities(ctx context.Context, reservationID string, qty int64, expire bool) error {
	if strings.TrimSpace(reservationID) == "" {
		return nil
	}
	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var acctID, instID, status string
		var remQty, settledQty int64
		err := tx.QueryRow(ctx, `
			SELECT account_id, instrument_id, remaining_quantity, settled_quantity, status
			FROM security_reservations
			WHERE id = $1
			FOR UPDATE`, reservationID,
		).Scan(&acctID, &instID, &remQty, &settledQty, &status)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if remQty == 0 || status == "RELEASED" || status == "EXPIRED" || status == "SETTLED" {
			return nil
		}

		releaseAmt := qty
		if releaseAmt <= 0 || releaseAmt > remQty {
			releaseAmt = remQty
		}

		var dummy int64
		if err := tx.QueryRow(ctx, `
			SELECT reserved_quantity FROM positions
			WHERE account_id = $1 AND instrument_id = $2
			FOR UPDATE`, acctID, instID,
		).Scan(&dummy); err != nil {
			return err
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

// BeginIdempotency atomically claims (user_id, idempotency_key) or returns an existing state/conflict.
func (s *PostgresOrderStore) BeginIdempotency(ctx context.Context, userID, key, requestHash string) (IdempotencyRecord, error) {
	var rec IdempotencyRecord
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			INSERT INTO order_idempotency_keys (
				user_id, idempotency_key, request_hash, processing_state
			)
			VALUES ($1, $2, $3, 'IN_PROGRESS')
			ON CONFLICT (user_id, idempotency_key) DO NOTHING`,
			userID, key, requestHash,
		)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			rec = IdempotencyRecord{State: "NEW"}
			return nil
		}

		var storedHash, procState string
		var orderID *string
		var respStatus int
		var respPayload []byte
		if err := tx.QueryRow(ctx, `
			SELECT request_hash, order_id, processing_state, response_status, response_payload
			FROM order_idempotency_keys
			WHERE user_id = $1 AND idempotency_key = $2
			FOR UPDATE`, userID, key,
		).Scan(&storedHash, &orderID, &procState, &respStatus, &respPayload); err != nil {
			return err
		}

		if storedHash != requestHash {
			rec = IdempotencyRecord{State: "CONFLICT"}
			return nil
		}
		if orderID != nil {
			rec.OrderID = *orderID
		}
		rec.State = procState
		rec.ResponseStatus = respStatus
		rec.ResponsePayload = respPayload
		return nil
	})
	return rec, err
}

// CompleteIdempotency stores the final response payload for future safe retries.
func (s *PostgresOrderStore) CompleteIdempotency(ctx context.Context, userID, key, orderID string, statusCode int, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	var oidPtr *string
	if strings.TrimSpace(orderID) != "" {
		oidPtr = &orderID
	}
	_, err = s.pool.Exec(ctx, `
		UPDATE order_idempotency_keys
		SET order_id = COALESCE($3, order_id),
		    processing_state = 'COMPLETED',
		    response_status = $4,
		    response_payload = $5,
		    updated_at = NOW()
		WHERE user_id = $1 AND idempotency_key = $2`,
		userID, key, oidPtr, statusCode, raw,
	)
	return err
}

// FailIdempotency marks a failed attempt and stores its error response.
func (s *PostgresOrderStore) FailIdempotency(ctx context.Context, userID, key string, statusCode int, errPayload any) {
	raw, _ := json.Marshal(errPayload)
	_, _ = s.pool.Exec(ctx, `
		UPDATE order_idempotency_keys
		SET processing_state = 'FAILED',
		    response_status = $3,
		    response_payload = $4,
		    updated_at = NOW()
		WHERE user_id = $1 AND idempotency_key = $2`,
		userID, key, statusCode, raw,
	)
}

// CreateAcceptedOrderWithOutbox persists a newly validated & reserved order, its initial lifecycle events,
// and the trading.orders.accepted outbox record in one PostgreSQL transaction.
func (s *PostgresOrderStore) CreateAcceptedOrderWithOutbox(ctx context.Context, ord domain.Order) error {
	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO orders (
				id, user_id, account_id, exchange_id, symbol, instrument_id,
				side, order_type, time_in_force, currency,
				quantity, filled_quantity, remaining_quantity,
				limit_price_minor, stop_price_minor, avg_fill_price_minor, cumulative_notional_minor,
				status, rejection_reason, reservation_id, reserved_amount_minor,
				idempotency_key, correlation_id, expires_at, created_at, updated_at
			)
			VALUES (
				$1, $2, $3, $4, $5, $6,
				$7, $8, $9, $10,
				$11, $12, $13,
				$14, $15, $16, $17,
				$18, $19, $20, $21,
				$22, $23, $24, $25, $26
			)`,
			ord.ID, ord.UserID, ord.AccountID, ord.ExchangeID, ord.Symbol, ord.InstrumentID,
			ord.Side, ord.OrderType, ord.TimeInForce, ord.Currency,
			ord.Quantity, ord.FilledQuantity, ord.RemainingQuantity,
			ord.LimitPriceMinor, ord.StopPriceMinor, ord.AvgFillPriceMinor, ord.CumulativeNotionalMinor,
			ord.Status, ord.RejectionReason, ord.ReservationID, ord.ReservedAmountMinor,
			ord.IdempotencyKey, ord.CorrelationID, ord.ExpiresAt, ord.CreatedAt, ord.UpdatedAt,
		); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return apperrors.New(apperrors.CodeAlreadyExists, "duplicate order")
			}
			return err
		}

		if err := insertOrderEventTx(ctx, tx, ord.ID, 1, domain.StatusPendingValidation, ord.Status, "risk validated and reserved", "order-service", map[string]any{
			"reservation_id":        ord.ReservationID,
			"reserved_amount_minor": ord.ReservedAmountMinor,
		}); err != nil {
			return err
		}

		return insertOutboxTx(ctx, tx, TopicOrdersAccepted, ord.InstrumentID, "trading.orders.accepted", ord.ID, ord.CorrelationID, ord.ID, map[string]any{
			"order_id":       ord.ID,
			"user_id":        ord.UserID,
			"account_id":     ord.AccountID,
			"instrument_id":  ord.InstrumentID,
			"exchange_id":    ord.ExchangeID,
			"symbol":         ord.Symbol,
			"currency":       ord.Currency,
			"side":           ord.Side,
			"order_type":     ord.OrderType,
			"time_in_force":  ord.TimeInForce,
			"quantity":       ord.Quantity,
			"reservation_id": ord.ReservationID,
			"status":         ord.Status,
		})
	})
}

// ApplyMatchingOutcome atomically updates order fill counts, weighted notional, status,
// order_events history, and outbox notifications, returning the updated Order.
func (s *PostgresOrderStore) ApplyMatchingOutcome(
	ctx context.Context,
	orderID, newStatus string,
	filledQty, remainingQty, avgFillPriceMinor, addNotionalMinor int64,
	reason, actor string,
) (domain.Order, error) {
	var updated domain.Order
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		cur, err := scanOrderRow(tx.QueryRow(ctx, `SELECT `+orderSelectCols+` FROM orders WHERE id = $1 FOR UPDATE`, orderID))
		if errors.Is(err, pgx.ErrNoRows) {
			return apperrors.New(apperrors.CodeNotFound, "order not found")
		}
		if err != nil {
			return err
		}

		// Ignore idempotent duplicate outcome when state and filled count match exactly.
		if cur.Status == newStatus && cur.FilledQuantity == filledQty && cur.RemainingQuantity == remainingQty {
			updated = cur
			return nil
		}
		if domain.IsTerminal(cur.Status) {
			// Terminal orders must never transition backward or cancel post-fill.
			updated = cur
			return nil
		}
		if filledQty < cur.FilledQuantity {
			// Ignore stale lower-fill delivery; preserve higher committed progress.
			updated = cur
			return nil
		}
		if !domain.CanTransition(cur.Status, newStatus) {
			return apperrors.New(apperrors.CodeConflict, fmt.Sprintf("invalid order transition %s -> %s", cur.Status, newStatus))
		}
		if newStatus == domain.StatusFilled && filledQty < cur.Quantity {
			return apperrors.New(apperrors.CodeConflict, "cannot mark order FILLED below original quantity")
		}
		if filledQty+remainingQty != cur.Quantity {
			return apperrors.New(apperrors.CodeConflict, "quantity conservation invariant violated")
		}

		cumNotional := cur.CumulativeNotionalMinor + addNotionalMinor
		if addNotionalMinor == 0 && filledQty > 0 && avgFillPriceMinor > 0 && cur.CumulativeNotionalMinor == 0 {
			cumNotional = filledQty * avgFillPriceMinor
		}
		computedAvg := avgFillPriceMinor
		if filledQty > 0 && cumNotional > 0 {
			computedAvg = cumNotional / filledQty
		}

		now := time.Now().UTC()
		if _, err := tx.Exec(ctx, `
			UPDATE orders
			SET status = $2,
			    filled_quantity = $3,
			    remaining_quantity = $4,
			    avg_fill_price_minor = $5,
			    cumulative_notional_minor = $6,
			    rejection_reason = CASE WHEN $7 <> '' THEN $7 ELSE rejection_reason END,
			    updated_at = $8
			WHERE id = $1`,
			orderID, newStatus, filledQty, remainingQty, computedAvg, cumNotional, reason, now,
		); err != nil {
			return err
		}

		nextSeq, err := nextOrderEventSeqTx(ctx, tx, orderID)
		if err != nil {
			return err
		}
		if err := insertOrderEventTx(ctx, tx, orderID, nextSeq, cur.Status, newStatus, reason, actor, map[string]any{
			"filled_quantity":    filledQty,
			"remaining_quantity": remainingQty,
			"avg_fill_price":     computedAvg,
		}); err != nil {
			return err
		}

		topic := TopicOrdersUpdated
		evType := "trading.orders.updated"
		if newStatus == domain.StatusCancelled || newStatus == domain.StatusExpired {
			topic = TopicOrdersCancelled
			evType = "trading.orders.cancelled"
		}
		if err := insertOutboxTx(ctx, tx, topic, cur.InstrumentID, evType, cur.ID, cur.CorrelationID, cur.ID, map[string]any{
			"order_id":           cur.ID,
			"user_id":            cur.UserID,
			"account_id":         cur.AccountID,
			"instrument_id":      cur.InstrumentID,
			"status":             newStatus,
			"filled_quantity":    filledQty,
			"remaining_quantity": remainingQty,
			"avg_fill_price":     computedAvg,
			"reservation_id":     cur.ReservationID,
			"reason":             reason,
		}); err != nil {
			return err
		}

		cur.Status = newStatus
		cur.FilledQuantity = filledQty
		cur.RemainingQuantity = remainingQty
		cur.AvgFillPriceMinor = computedAvg
		cur.CumulativeNotionalMinor = cumNotional
		cur.UpdatedAt = now
		if reason != "" {
			cur.RejectionReason = reason
		}
		updated = cur
		return nil
	})
	return updated, err
}

// GetOrder fetches a user-scoped order and its complete event timeline.
func (s *PostgresOrderStore) GetOrder(ctx context.Context, userID, orderID string) (domain.Order, []domain.OrderEvent, error) {
	ord, err := scanOrderRow(s.pool.QueryRow(ctx, `SELECT `+orderSelectCols+` FROM orders WHERE id = $1`, orderID))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Order{}, nil, apperrors.New(apperrors.CodeNotFound, "order not found")
	}
	if err != nil {
		return domain.Order{}, nil, err
	}
	if userID != "" && ord.UserID != userID {
		return domain.Order{}, nil, apperrors.New(apperrors.CodeForbidden, "cannot access another user's order")
	}

	rows, err := s.pool.Query(ctx, `
		SELECT id, order_id, event_sequence, from_status, to_status, reason, actor, metadata, created_at
		FROM order_events
		WHERE order_id = $1
		ORDER BY event_sequence ASC`, orderID)
	if err != nil {
		return domain.Order{}, nil, err
	}
	defer rows.Close()

	var evs []domain.OrderEvent
	for rows.Next() {
		var e domain.OrderEvent
		var rawMeta []byte
		if err := rows.Scan(&e.ID, &e.OrderID, &e.EventSequence, &e.FromStatus, &e.ToStatus, &e.Reason, &e.Actor, &rawMeta, &e.CreatedAt); err != nil {
			return domain.Order{}, nil, err
		}
		_ = json.Unmarshal(rawMeta, &e.Metadata)
		evs = append(evs, e)
	}
	return ord, evs, rows.Err()
}

// ListOrders returns paginated user-scoped orders filtered by optional fields.
func (s *PostgresOrderStore) ListOrders(ctx context.Context, f ListOrdersFilter) ([]domain.Order, int, error) {
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	offset := max(f.Offset, 0)

	rows, err := s.pool.Query(ctx, `
		SELECT `+orderSelectCols+`
		FROM orders
		WHERE user_id = $1
		  AND ($2 = '' OR account_id = $2)
		  AND ($3 = '' OR exchange_id = $3)
		  AND ($4 = '' OR symbol = $4)
		  AND ($5 = '' OR status = $5)
		ORDER BY created_at DESC
		LIMIT $6 OFFSET $7`,
		f.UserID, strings.TrimSpace(f.AccountID), strings.ToUpper(strings.TrimSpace(f.ExchangeID)),
		strings.ToUpper(strings.TrimSpace(f.Symbol)), strings.ToUpper(strings.TrimSpace(f.Status)), limit, offset,
	)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var items []domain.Order
	for rows.Next() {
		o, err := scanOrderRow(rows)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, o)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	var total int
	err = s.pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM orders
		WHERE user_id = $1
		  AND ($2 = '' OR account_id = $2)
		  AND ($3 = '' OR exchange_id = $3)
		  AND ($4 = '' OR symbol = $4)
		  AND ($5 = '' OR status = $5)`,
		f.UserID, strings.TrimSpace(f.AccountID), strings.ToUpper(strings.TrimSpace(f.ExchangeID)),
		strings.ToUpper(strings.TrimSpace(f.Symbol)), strings.ToUpper(strings.TrimSpace(f.Status)),
	).Scan(&total)
	return items, total, err
}

// PublishPendingOutbox reads pending order_outbox events and publishes them reliably to Kafka.
func (s *PostgresOrderStore) PublishPendingOutbox(ctx context.Context, producer *kafka.Producer, batchSize int) (int, error) {
	if producer == nil {
		return 0, nil
	}
	if batchSize <= 0 {
		batchSize = 50
	}
	type outboxRow struct {
		id         string
		topic      string
		partKey    string
		payload    []byte
		retryCount int
	}
	var batch []outboxRow
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id, topic, partition_key, payload, retry_count
			FROM order_outbox
			WHERE status = 'PENDING' AND next_attempt_at <= NOW()
			ORDER BY created_at ASC
			LIMIT $1
			FOR UPDATE SKIP LOCKED`, batchSize)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r outboxRow
			if err := rows.Scan(&r.id, &r.topic, &r.partKey, &r.payload, &r.retryCount); err != nil {
				return err
			}
			batch = append(batch, r)
		}
		return rows.Err()
	})
	if err != nil {
		return 0, err
	}

	published := 0
	for _, r := range batch {
		var env events.Envelope
		if err := json.Unmarshal(r.payload, &env); err != nil {
			_, _ = s.pool.Exec(ctx, `UPDATE order_outbox SET status = 'FAILED', last_error = $2 WHERE id = $1`, r.id, err.Error())
			continue
		}
		if err := producer.Publish(ctx, r.topic, r.partKey, env); err != nil {
			backoffSec := min(1<<(min(r.retryCount, 5)), 30)
			_, _ = s.pool.Exec(ctx, `
				UPDATE order_outbox
				SET retry_count = retry_count + 1,
				    last_error = $2,
				    next_attempt_at = NOW() + ($3 * INTERVAL '1 second')
				WHERE id = $1`, r.id, err.Error(), backoffSec)
			continue
		}
		if _, err := s.pool.Exec(ctx, `UPDATE order_outbox SET status = 'PUBLISHED', published_at = NOW(), last_error = '' WHERE id = $1`, r.id); err == nil {
			published++
		}
	}
	return published, nil
}

// RunOutboxRelay polls order_outbox periodically until ctx is cancelled.
func (s *PostgresOrderStore) RunOutboxRelay(ctx context.Context, producer *kafka.Producer, interval time.Duration, log *slog.Logger) {
	if producer == nil {
		return
	}
	if interval <= 0 {
		interval = 100 * time.Millisecond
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
			if _, err := s.PublishPendingOutbox(ctx, producer, 50); err != nil && ctx.Err() == nil {
				log.Warn("order outbox relay error", "error", err)
			}
		}
	}
}

const orderSelectCols = `
	id, user_id, account_id, exchange_id, symbol, instrument_id,
	side, order_type, time_in_force, currency,
	quantity, filled_quantity, remaining_quantity,
	limit_price_minor, stop_price_minor, avg_fill_price_minor, cumulative_notional_minor,
	status, rejection_reason, reservation_id, reserved_amount_minor,
	idempotency_key, correlation_id, expires_at, created_at, updated_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanOrderRow(row rowScanner) (domain.Order, error) {
	var o domain.Order
	err := row.Scan(
		&o.ID, &o.UserID, &o.AccountID, &o.ExchangeID, &o.Symbol, &o.InstrumentID,
		&o.Side, &o.OrderType, &o.TimeInForce, &o.Currency,
		&o.Quantity, &o.FilledQuantity, &o.RemainingQuantity,
		&o.LimitPriceMinor, &o.StopPriceMinor, &o.AvgFillPriceMinor, &o.CumulativeNotionalMinor,
		&o.Status, &o.RejectionReason, &o.ReservationID, &o.ReservedAmountMinor,
		&o.IdempotencyKey, &o.CorrelationID, &o.ExpiresAt, &o.CreatedAt, &o.UpdatedAt,
	)
	return o, err
}

func nextOrderEventSeqTx(ctx context.Context, tx pgx.Tx, orderID string) (int64, error) {
	var next int64
	err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(event_sequence), 0) + 1 FROM order_events WHERE order_id = $1`, orderID).Scan(&next)
	return next, err
}

func insertOrderEventTx(ctx context.Context, tx pgx.Tx, orderID string, seq int64, from, to, reason, actor string, meta map[string]any) error {
	rawMeta, _ := json.Marshal(meta)
	_, err := tx.Exec(ctx, `
		INSERT INTO order_events (id, order_id, event_sequence, from_status, to_status, reason, actor, metadata, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NOW())`,
		uuid.NewString(), orderID, seq, from, to, reason, actor, rawMeta,
	)
	return err
}

func insertOutboxTx(ctx context.Context, tx pgx.Tx, topic, partKey, eventType, aggID, corrID, causID string, payload any) error {
	env, err := events.NewEnvelope(eventType, "v1", aggID, corrID, causID, "order-service", payload)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO order_outbox (id, event_id, topic, partition_key, event_type, aggregate_id, payload, status, next_attempt_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'PENDING', NOW())`,
		uuid.NewString(), env.EventID, topic, partKey, env.EventType, env.AggregateID, raw,
	)
	return err
}

// EnqueueOutboxEvent persists a standalone domain/alert outbox event into order_outbox.
func (s *PostgresOrderStore) EnqueueOutboxEvent(ctx context.Context, topic, partKey, eventType, aggID, corrID, causID string, payload any) error {
	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		return insertOutboxTx(ctx, tx, topic, partKey, eventType, aggID, corrID, causID, payload)
	})
}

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
	"tickr/pkg/outbox"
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
	Attempt         int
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

// BeginIdempotency atomically claims (user_id, idempotency_key) or returns an existing state/conflict,
// reclaiming stale IN_PROGRESS leases after 30s and permitting retries for transient >= 500 failures.
func (s *PostgresOrderStore) BeginIdempotency(ctx context.Context, userID, key, requestHash string) (IdempotencyRecord, error) {
	var rec IdempotencyRecord
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			INSERT INTO order_idempotency_keys (
				user_id, idempotency_key, request_hash, processing_state, attempt
			)
			VALUES ($1, $2, $3, 'IN_PROGRESS', 1)
			ON CONFLICT (user_id, idempotency_key) DO NOTHING`,
			userID, key, requestHash,
		)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			rec = IdempotencyRecord{State: "NEW", Attempt: 1}
			return nil
		}

		var storedHash, procState string
		var orderID *string
		var respStatus, attempt int
		var respPayload []byte
		var updatedAt time.Time
		if err := tx.QueryRow(ctx, `
			SELECT request_hash, order_id, processing_state, response_status, response_payload, attempt, updated_at
			FROM order_idempotency_keys
			WHERE user_id = $1 AND idempotency_key = $2
			FOR UPDATE`, userID, key,
		).Scan(&storedHash, &orderID, &procState, &respStatus, &respPayload, &attempt, &updatedAt); err != nil {
			return err
		}

		if storedHash != requestHash {
			rec = IdempotencyRecord{State: "CONFLICT"}
			return nil
		}
		if orderID != nil {
			rec.OrderID = *orderID
		}
		if procState == "IN_PROGRESS" && time.Since(updatedAt) > 30*time.Second {
			if _, err := tx.Exec(ctx, `
				UPDATE order_idempotency_keys SET updated_at = NOW() WHERE user_id = $1 AND idempotency_key = $2`,
				userID, key,
			); err != nil {
				return err
			}
			rec.State = "NEW"
			rec.Attempt = max(1, attempt)
			return nil
		}
		if procState == "FAILED" && respStatus >= 500 {
			nextAttempt := max(1, attempt) + 1
			if _, err := tx.Exec(ctx, `
				UPDATE order_idempotency_keys
				SET processing_state = 'IN_PROGRESS', attempt = $3, updated_at = NOW()
				WHERE user_id = $1 AND idempotency_key = $2`,
				userID, key, nextAttempt,
			); err != nil {
				return err
			}
			rec.State = "NEW"
			rec.Attempt = nextAttempt
			return nil
		}
		rec.State = procState
		rec.ResponseStatus = respStatus
		rec.ResponsePayload = respPayload
		rec.Attempt = max(1, attempt)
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
// cumNotionalMinor is the order's total executed notional as reported by matching-engine, not an
// increment: concurrent callers read the row before this transaction locks it, so increments
// computed from that stale read would count the same fill twice.
func (s *PostgresOrderStore) ApplyMatchingOutcome(
	ctx context.Context,
	orderID, newStatus string,
	filledQty, remainingQty, avgFillPriceMinor, cumNotionalMinor int64,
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

		cumNotional := cur.CumulativeNotionalMinor
		if filledQty > cur.FilledQuantity {
			if cumNotionalMinor <= 0 {
				cumNotionalMinor = filledQty * avgFillPriceMinor
			}
			cumNotional = max(cumNotional, cumNotionalMinor)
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
		return domain.Order{}, nil, apperrors.New(apperrors.CodeNotFound, "order not found")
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

func parseOrderStatusFilter(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	upper := strings.ToUpper(trimmed)
	if upper == "ACTIVE" {
		return []string{
			domain.StatusPendingValidation,
			domain.StatusAccepted,
			domain.StatusOpen,
			domain.StatusPartiallyFilled,
			domain.StatusPendingCancel,
		}
	}
	parts := strings.Split(upper, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ListOrders returns paginated user-scoped orders filtered by optional fields.
func (s *PostgresOrderStore) ListOrders(ctx context.Context, f ListOrdersFilter) ([]domain.Order, int, error) {
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	offset := max(f.Offset, 0)
	statuses := parseOrderStatusFilter(f.Status)

	rows, err := s.pool.Query(ctx, `
		SELECT `+orderSelectCols+`
		FROM orders
		WHERE user_id = $1
		  AND ($2 = '' OR account_id = $2)
		  AND ($3 = '' OR exchange_id = $3)
		  AND ($4 = '' OR symbol = $4)
		  AND ($5::text[] IS NULL OR status = ANY($5::text[]))
		ORDER BY created_at DESC
		LIMIT $6 OFFSET $7`,
		f.UserID, strings.TrimSpace(f.AccountID), strings.ToUpper(strings.TrimSpace(f.ExchangeID)),
		strings.ToUpper(strings.TrimSpace(f.Symbol)), statuses, limit, offset,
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
		  AND ($5::text[] IS NULL OR status = ANY($5::text[]))`,
		f.UserID, strings.TrimSpace(f.AccountID), strings.ToUpper(strings.TrimSpace(f.ExchangeID)),
		strings.ToUpper(strings.TrimSpace(f.Symbol)), statuses,
	).Scan(&total)
	return items, total, err
}

// PublishPendingOutbox reads pending order_outbox events and publishes them reliably via shared pkg/outbox.
func (s *PostgresOrderStore) PublishPendingOutbox(ctx context.Context, producer *kafka.Producer, batchSize int) (int, error) {
	r, err := outbox.NewRelay(s.pool, outbox.Config{Table: "order_outbox"})
	if err != nil {
		return 0, err
	}
	return r.PublishPending(ctx, producer, batchSize)
}

// RunOutboxRelay polls order_outbox periodically until ctx is cancelled.
func (s *PostgresOrderStore) RunOutboxRelay(ctx context.Context, producer *kafka.Producer, interval time.Duration, log *slog.Logger) {
	r, err := outbox.NewRelay(s.pool, outbox.Config{Table: "order_outbox"})
	if err != nil {
		return
	}
	r.Run(ctx, producer, interval, log)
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
		INSERT INTO order_outbox (id, event_id, topic, partition_key, event_type, aggregate_id, payload, status, next_attempt_at, created_at)
		-- clock_timestamp(), not NOW(): rows of one transaction must keep their emission order for the FIFO relay.
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'PENDING', NOW(), clock_timestamp())`,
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

// EnqueueReleaseTask durably queues a reservation release task once per order reservation.
// A retried submission reuses the order ID with a new reservation, so a finished task for an
// older reservation is replaced. Returns (true, nil) if this release is already queued or done.
func (s *PostgresOrderStore) EnqueueReleaseTask(ctx context.Context, task domain.ReleaseTask) (bool, error) {
	if strings.TrimSpace(task.OrderID) == "" || strings.TrimSpace(task.ReservationID) == "" {
		return true, nil
	}
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO order_release_tasks (
			order_id, user_id, account_id, side, currency, reservation_id,
			correlation_id, release_amount_minor, expire, idempotency_key,
			status, next_attempt_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'PENDING', NOW() + INTERVAL '5 seconds')
		ON CONFLICT (order_id) DO UPDATE
		SET side = EXCLUDED.side,
		    currency = EXCLUDED.currency,
		    account_id = EXCLUDED.account_id,
		    reservation_id = EXCLUDED.reservation_id,
		    correlation_id = EXCLUDED.correlation_id,
		    release_amount_minor = EXCLUDED.release_amount_minor,
		    expire = EXCLUDED.expire,
		    idempotency_key = EXCLUDED.idempotency_key,
		    status = 'PENDING', attempts = 0, last_error = '', completed_at = NULL,
		    next_attempt_at = EXCLUDED.next_attempt_at, updated_at = NOW()
		WHERE order_release_tasks.status = 'DONE'
		  AND order_release_tasks.reservation_id <> EXCLUDED.reservation_id`,
		task.OrderID, task.UserID, task.AccountID, task.Side, task.Currency, task.ReservationID,
		task.CorrelationID, task.ReleaseAmountMinor, task.Expire, task.IdempotencyKey,
	)
	if err != nil {
		return false, err
	}
	// If another caller or concurrent path already queued (or completed) this order's release task,
	// skip immediate duplicate execution and let the owner or delayed sweeper drive completion.
	return tag.RowsAffected() == 0, nil
}

// ClaimPendingReleaseTasks claims due reservation release tasks with SKIP LOCKED.
func (s *PostgresOrderStore) ClaimPendingReleaseTasks(ctx context.Context, limit int) ([]domain.ReleaseTask, error) {
	if limit <= 0 {
		limit = 25
	}
	var out []domain.ReleaseTask
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT order_id, user_id, account_id, side, currency, reservation_id,
			       correlation_id, release_amount_minor, expire, idempotency_key
			FROM order_release_tasks
			WHERE status = 'PENDING' AND next_attempt_at <= NOW()
			ORDER BY next_attempt_at ASC
			LIMIT $1
			FOR UPDATE SKIP LOCKED`, limit)
		if err != nil {
			return err
		}
		defer rows.Close()

		var claimedIDs []string
		for rows.Next() {
			var t domain.ReleaseTask
			if err := rows.Scan(
				&t.OrderID, &t.UserID, &t.AccountID, &t.Side, &t.Currency, &t.ReservationID,
				&t.CorrelationID, &t.ReleaseAmountMinor, &t.Expire, &t.IdempotencyKey,
			); err != nil {
				return err
			}
			out = append(out, t)
			claimedIDs = append(claimedIDs, t.OrderID)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, oid := range claimedIDs {
			if _, err := tx.Exec(ctx, `
				UPDATE order_release_tasks
				SET attempts = attempts + 1, next_attempt_at = NOW() + INTERVAL '5 seconds', updated_at = NOW()
				WHERE order_id = $1`, oid); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

// CompleteReleaseTask marks a queued release task as DONE.
func (s *PostgresOrderStore) CompleteReleaseTask(ctx context.Context, orderID string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE order_release_tasks
		SET status = 'DONE', last_error = '', completed_at = NOW(), updated_at = NOW()
		WHERE order_id = $1`, orderID)
	return err
}

// RescheduleReleaseTask records a transient release failure for a future sweep attempt.
func (s *PostgresOrderStore) RescheduleReleaseTask(ctx context.Context, orderID string, nextAttempt time.Time, lastErr string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE order_release_tasks
		SET last_error = $2, next_attempt_at = $3, updated_at = NOW()
		WHERE order_id = $1 AND status = 'PENDING'`, orderID, lastErr, nextAttempt)
	return err
}

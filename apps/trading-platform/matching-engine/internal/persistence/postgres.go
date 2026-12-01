// Package persistence implements durable ACID PostgreSQL storage for matching commands,
// immutable trade executions, ordered matching events, periodic order-book snapshots, and Kafka outbox.
package persistence

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"tickr/apps/trading-platform/matching-engine/internal/matching"
	"tickr/pkg/database"
	"tickr/pkg/events"
	"tickr/pkg/kafka"
)

const (
	TopicTradesExecuted  = "trading.trades.executed"
	TopicOrdersUpdated   = "trading.orders.updated"
	TopicOrdersCancelled = "trading.orders.cancelled"
)

// PostgresStore persists matching state transitions, executions, snapshots, and outbox events in tickr_trading.
type PostgresStore struct {
	pool *pgxpool.Pool
}

// NewPostgresStore creates a PostgresStore backed by pool.
func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

// PersistCommandResult atomically writes command deduplication, generated trades, ordered events,
// outbox records, and optional periodic snapshots in one PostgreSQL transaction.
func (s *PostgresStore) PersistCommandResult(
	ctx context.Context,
	cmd matching.Command,
	res matching.CommandResult,
	snapshot *matching.EngineSnapshot,
) error {
	// Skip writing idle market price ticks that produced no triggers, trades, or expirations.
	if cmd.Type == matching.CmdPriceTick && len(res.Trades) == 0 && len(res.Events) == 0 && snapshot == nil {
		return nil
	}

	rawCmd, err := json.Marshal(cmd)
	if err != nil {
		return fmt.Errorf("marshal matching command: %w", err)
	}
	rawRes, err := json.Marshal(res)
	if err != nil {
		return fmt.Errorf("marshal command result: %w", err)
	}

	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		cmdID := cmd.CommandID
		if cmdID == "" {
			cmdID = uuid.NewString()
		}

		tag, err := tx.Exec(ctx, `
			INSERT INTO matching_commands (
				command_id, instrument_id, order_id, command_type, sequence_number, payload, result_payload, processed_at
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (command_id) DO NOTHING`,
			cmdID, cmd.InstrumentID, cmd.OrderID, cmd.Type, res.SequenceNumber, rawCmd, rawRes, res.ProcessedAt,
		)
		if err != nil {
			return fmt.Errorf("insert matching_command: %w", err)
		}
		if tag.RowsAffected() == 0 {
			// Command already durably persisted earlier; skip duplicate writes cleanly.
			return nil
		}

		for _, tr := range res.Trades {
			if _, err := tx.Exec(ctx, `
				INSERT INTO trades (
					trade_id, instrument_id, exchange_id, symbol, currency, match_sequence,
					price_minor, quantity, buy_order_id, sell_order_id,
					buyer_user_id, seller_user_id, buyer_account_id, seller_account_id,
					buy_reservation_id, sell_reservation_id,
					aggressor_side, counterparty_type, liquidity_role, correlation_id, executed_at
				)
				VALUES (
					$1, $2, $3, $4, $5, $6,
					$7, $8, $9, $10,
					$11, $12, $13, $14,
					$15, $16,
					$17, $18, $19, $20, $21
				)
				ON CONFLICT (trade_id) DO NOTHING`,
				tr.TradeID, tr.InstrumentID, tr.ExchangeID, tr.Symbol, tr.Currency, tr.MatchSequence,
				tr.PriceMinor, tr.Quantity, tr.BuyOrderID, tr.SellOrderID,
				tr.BuyerUserID, tr.SellerUserID, tr.BuyerAccountID, tr.SellerAccountID,
				tr.BuyReservationID, tr.SellReservationID,
				tr.AggressorSide, tr.CounterpartyType, tr.LiquidityRole, tr.CorrelationID, tr.ExecutedAt,
			); err != nil {
				return fmt.Errorf("insert trade %s: %w", tr.TradeID, err)
			}
		}

		for _, ev := range res.Events {
			rawPayload, err := json.Marshal(ev.Payload)
			if err != nil {
				return fmt.Errorf("marshal event payload: %w", err)
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO matching_events (
					id, instrument_id, event_sequence, command_id, order_id, event_type, payload, created_at
				)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
				ON CONFLICT (instrument_id, event_sequence) DO NOTHING`,
				uuid.NewString(), ev.InstrumentID, ev.EventSequence, cmdID, ev.OrderID, ev.EventType, rawPayload, ev.Timestamp,
			); err != nil {
				return fmt.Errorf("insert matching_event seq=%d: %w", ev.EventSequence, err)
			}

			topic := outboxTopicForEvent(ev.EventType)
			if topic == "" {
				continue
			}
			aggID := ev.OrderID
			if aggID == "" {
				aggID = ev.InstrumentID
			}
			env, err := events.NewEnvelope(ev.EventType, "v1", aggID, cmd.CorrelationID, cmdID, "matching-engine", ev.Payload)
			if err != nil {
				return fmt.Errorf("build envelope: %w", err)
			}
			rawEnv, err := json.Marshal(env)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO matching_outbox (
					id, event_id, topic, partition_key, event_type, aggregate_id, payload, status, next_attempt_at
				)
				VALUES ($1, $2, $3, $4, $5, $6, $7, 'PENDING', NOW())`,
				uuid.NewString(), env.EventID, topic, ev.InstrumentID, env.EventType, env.AggregateID, rawEnv,
			); err != nil {
				return fmt.Errorf("insert matching_outbox: %w", err)
			}
		}

		if snapshot != nil {
			rawSnap, err := json.Marshal(snapshot)
			if err != nil {
				return fmt.Errorf("marshal snapshot: %w", err)
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO order_book_snapshots (id, instrument_id, last_sequence, snapshot_payload, created_at)
				VALUES ($1, $2, $3, $4, NOW())`,
				uuid.NewString(), snapshot.InstrumentID, snapshot.LastSequence, rawSnap,
			); err != nil {
				return fmt.Errorf("insert order_book_snapshot: %w", err)
			}
		}
		return nil
	})
}

// SaveSnapshots writes current snapshots explicitly (e.g., on clean shutdown).
func (s *PostgresStore) SaveSnapshots(ctx context.Context, snaps []matching.EngineSnapshot) error {
	for _, snap := range snaps {
		rawSnap, err := json.Marshal(snap)
		if err != nil {
			return err
		}
		if _, err := s.pool.Exec(ctx, `
			INSERT INTO order_book_snapshots (id, instrument_id, last_sequence, snapshot_payload, created_at)
			VALUES ($1, $2, $3, $4, NOW())`,
			uuid.NewString(), snap.InstrumentID, snap.LastSequence, rawSnap,
		); err != nil {
			return err
		}
	}
	return nil
}

// PublishPendingOutbox publishes up to batchSize pending matching_outbox records to Kafka.
func (s *PostgresStore) PublishPendingOutbox(ctx context.Context, producer *kafka.Producer, batchSize int) (int, error) {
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

	var rowsData []outboxRow
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id, topic, partition_key, payload, retry_count
			FROM matching_outbox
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
			rowsData = append(rowsData, r)
		}
		return rows.Err()
	})
	if err != nil {
		return 0, err
	}

	published := 0
	for _, r := range rowsData {
		var env events.Envelope
		if err := json.Unmarshal(r.payload, &env); err != nil {
			_, _ = s.pool.Exec(ctx, `
				UPDATE matching_outbox SET status = 'FAILED', last_error = $2 WHERE id = $1`,
				r.id, err.Error(),
			)
			continue
		}
		if err := producer.Publish(ctx, r.topic, r.partKey, env); err != nil {
			backoffSec := min(1<<(min(r.retryCount, 5)), 30)
			_, _ = s.pool.Exec(ctx, `
				UPDATE matching_outbox
				SET retry_count = retry_count + 1,
				    last_error = $2,
				    next_attempt_at = NOW() + ($3 * INTERVAL '1 second')
				WHERE id = $1`,
				r.id, err.Error(), backoffSec,
			)
			continue
		}
		if _, err := s.pool.Exec(ctx, `
			UPDATE matching_outbox SET status = 'PUBLISHED', published_at = NOW(), last_error = '' WHERE id = $1`,
			r.id,
		); err == nil {
			published++
		}
	}
	return published, nil
}

// RunOutboxRelay polls matching_outbox reliably until ctx is cancelled.
func (s *PostgresStore) RunOutboxRelay(ctx context.Context, producer *kafka.Producer, interval time.Duration, log *slog.Logger) {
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
				log.Warn("matching outbox relay error", "error", err)
			}
		}
	}
}

func outboxTopicForEvent(eventType string) string {
	switch eventType {
	case matching.EventTradeExecuted:
		return TopicTradesExecuted
	case matching.EventOrderCancelled, matching.EventOrderExpired:
		return TopicOrdersCancelled
	case matching.EventOrderOpened, matching.EventOrderPartiallyFilled, matching.EventOrderFilled,
		matching.EventOrderModified, matching.EventOrderTriggered, matching.EventMatchingRejected:
		return TopicOrdersUpdated
	default:
		return ""
	}
}

// Package persistence implements durable ACID PostgreSQL storage for matching commands,
// immutable trade executions, ordered matching events, periodic order-book snapshots, and Kafka outbox.
package persistence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"tickr/apps/trading-platform/matching-engine/internal/actors"
	"tickr/apps/trading-platform/matching-engine/internal/matching"
	"tickr/pkg/database"
	"tickr/pkg/events"
	"tickr/pkg/kafka"
	"tickr/pkg/outbox"
)

const (
	TopicTradesExecuted  = "trading.trades.executed"
	TopicOrdersUpdated   = "trading.orders.updated"
	TopicOrdersCancelled = "trading.orders.cancelled"
)

// PostgresStore persists matching state transitions, executions, snapshots, and outbox events in tickr_trading.
type PostgresStore struct {
	pool  *pgxpool.Pool
	relay *outbox.Relay
}

// NewPostgresStore creates a PostgresStore backed by pool.
func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	relay, _ := outbox.NewRelay(pool, outbox.Config{Table: "matching_outbox"})
	return &PostgresStore{pool: pool, relay: relay}
}

// PersistCommandResult atomically writes command deduplication, generated trades, ordered events,
// outbox records, and optional periodic snapshots in one PostgreSQL transaction.
func (s *PostgresStore) PersistCommandResult(
	ctx context.Context,
	cmd matching.Command,
	res matching.CommandResult,
	snapshot *matching.EngineSnapshot,
) error {
	// Skip writing idle market price ticks that neither changed lastMarketPrice, replaced the book, nor triggered/expired orders.
	if cmd.Type == matching.CmdPriceTick && !cmd.HasBook && !res.PriceUpdated && len(res.Trades) == 0 && len(res.Events) == 0 && snapshot == nil {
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

		var logOrdinal int64
		err := tx.QueryRow(ctx, `
			INSERT INTO matching_commands (
				command_id, instrument_id, order_id, command_type, sequence_number, payload, result_payload, processed_at
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (command_id) DO NOTHING
			RETURNING log_ordinal`,
			cmdID, cmd.InstrumentID, cmd.OrderID, cmd.Type, res.SequenceNumber, rawCmd, rawRes, res.ProcessedAt,
		).Scan(&logOrdinal)
		if errors.Is(err, pgx.ErrNoRows) {
			// Command already durably persisted earlier; load stored result so actor can revert ghost state.
			var rawStored []byte
			if qErr := tx.QueryRow(ctx, `SELECT result_payload FROM matching_commands WHERE command_id = $1`, cmdID).Scan(&rawStored); qErr != nil {
				return fmt.Errorf("load conflicting command %s: %w", cmdID, qErr)
			}
			var storedRes matching.CommandResult
			if uErr := json.Unmarshal(rawStored, &storedRes); uErr != nil {
				return fmt.Errorf("unmarshal conflicting command %s: %w", cmdID, uErr)
			}
			return &actors.DuplicateCommandError{StoredResult: storedRes}
		}
		if err != nil {
			return fmt.Errorf("insert matching_command: %w", err)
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
					id, event_id, topic, partition_key, event_type, aggregate_id, payload, status, next_attempt_at, created_at
				)
				-- clock_timestamp(), not NOW(): rows of one transaction must keep their emission order for the FIFO relay.
				VALUES ($1, $2, $3, $4, $5, $6, $7, 'PENDING', NOW(), clock_timestamp())`,
				uuid.NewString(), env.EventID, topic, ev.InstrumentID, env.EventType, env.AggregateID, rawEnv,
			); err != nil {
				return fmt.Errorf("insert matching_outbox: %w", err)
			}
		}

		if snapshot != nil {
			snapshot.LastLogOrdinal = logOrdinal
			rawSnap, err := json.Marshal(snapshot)
			if err != nil {
				return fmt.Errorf("marshal snapshot: %w", err)
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO order_book_snapshots (id, instrument_id, last_sequence, last_log_ordinal, snapshot_payload, created_at)
				VALUES ($1, $2, $3, $4, $5, NOW())`,
				uuid.NewString(), snapshot.InstrumentID, snapshot.LastSequence, snapshot.LastLogOrdinal, rawSnap,
			); err != nil {
				return fmt.Errorf("insert order_book_snapshot: %w", err)
			}
		}
		return nil
	})
}

// LookupCommandResult fetches a durably persisted command result by command_id.
func (s *PostgresStore) LookupCommandResult(ctx context.Context, commandID string) (matching.CommandResult, bool, error) {
	if commandID == "" {
		return matching.CommandResult{}, false, nil
	}
	var rawRes []byte
	err := s.pool.QueryRow(ctx, `SELECT result_payload FROM matching_commands WHERE command_id = $1`, commandID).Scan(&rawRes)
	if err == pgx.ErrNoRows {
		return matching.CommandResult{}, false, nil
	}
	if err != nil {
		return matching.CommandResult{}, false, err
	}
	var res matching.CommandResult
	if err := json.Unmarshal(rawRes, &res); err != nil {
		return matching.CommandResult{}, false, err
	}
	return res, true, nil
}

// SaveSnapshots writes current snapshots explicitly (e.g., on clean shutdown).
func (s *PostgresStore) SaveSnapshots(ctx context.Context, snaps []matching.EngineSnapshot) error {
	for _, snap := range snaps {
		if snap.LastLogOrdinal == 0 {
			_ = s.pool.QueryRow(ctx, `SELECT COALESCE(MAX(log_ordinal), 0) FROM matching_commands WHERE instrument_id = $1`, snap.InstrumentID).Scan(&snap.LastLogOrdinal)
		}
		rawSnap, err := json.Marshal(snap)
		if err != nil {
			return err
		}
		if _, err := s.pool.Exec(ctx, `
			INSERT INTO order_book_snapshots (id, instrument_id, last_sequence, last_log_ordinal, snapshot_payload, created_at)
			VALUES ($1, $2, $3, $4, $5, NOW())`,
			uuid.NewString(), snap.InstrumentID, snap.LastSequence, snap.LastLogOrdinal, rawSnap,
		); err != nil {
			return err
		}
	}
	return nil
}

// PruneCommandHistory bounds matching_commands and order_book_snapshots growth while retaining
// at least keepRecentBuffer commands below each instrument's latest persisted snapshot.
func (s *PostgresStore) PruneCommandHistory(ctx context.Context, keepRecentBuffer int64, keepSnapshots int) (int64, error) {
	if keepRecentBuffer < 10000 {
		keepRecentBuffer = 20000
	}
	if keepSnapshots <= 0 {
		keepSnapshots = 5
	}
	tag, err := s.pool.Exec(ctx, `
		WITH latest AS (
			SELECT instrument_id, MAX(last_log_ordinal) AS max_ord
			FROM order_book_snapshots
			WHERE last_log_ordinal > 0
			GROUP BY instrument_id
		)
		DELETE FROM matching_commands mc
		USING latest l
		WHERE mc.instrument_id = l.instrument_id
		  AND mc.log_ordinal < l.max_ord - $1`, keepRecentBuffer)
	if err != nil {
		return 0, err
	}
	_, _ = s.pool.Exec(ctx, `
		WITH ranked AS (
			SELECT id, ROW_NUMBER() OVER (PARTITION BY instrument_id ORDER BY last_log_ordinal DESC, last_sequence DESC, created_at DESC) AS rn
			FROM order_book_snapshots
		)
		DELETE FROM order_book_snapshots WHERE id IN (SELECT id FROM ranked WHERE rn > $1)`, keepSnapshots)
	return tag.RowsAffected(), nil
}

// RunRetentionPruner periodically prunes old compacted matching_commands and surplus snapshots.
func (s *PostgresStore) RunRetentionPruner(ctx context.Context, interval time.Duration, log *slog.Logger) {
	if interval <= 0 {
		interval = 5 * time.Minute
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
			pCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			_, err := s.PruneCommandHistory(pCtx, 20000, 5)
			cancel()
			if err != nil && ctx.Err() == nil {
				log.Warn("matching retention pruner error", "error", err)
			}
		}
	}
}

// PublishPendingOutbox publishes up to batchSize pending matching_outbox records to Kafka via shared pkg/outbox.
func (s *PostgresStore) PublishPendingOutbox(ctx context.Context, producer *kafka.Producer, batchSize int) (int, error) {
	r := s.relay
	if r == nil {
		var err error
		if r, err = outbox.NewRelay(s.pool, outbox.Config{Table: "matching_outbox"}); err != nil {
			return 0, err
		}
	}
	return r.PublishPending(ctx, producer, batchSize)
}

// RunOutboxRelay polls matching_outbox reliably until ctx is cancelled.
func (s *PostgresStore) RunOutboxRelay(ctx context.Context, producer *kafka.Producer, interval time.Duration, log *slog.Logger) {
	r := s.relay
	if r == nil {
		var err error
		if r, err = outbox.NewRelay(s.pool, outbox.Config{Table: "matching_outbox"}); err != nil {
			return
		}
	}
	r.Run(ctx, producer, interval, log)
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

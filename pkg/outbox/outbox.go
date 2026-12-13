// Package outbox implements a lease-backed, per-key FIFO ordered transactional outbox relay
// with bounded exponential retries and DEAD_LETTER routing across TICKR PostgreSQL services.
package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"tickr/pkg/database"
	"tickr/pkg/events"
	"tickr/pkg/kafka"
)

var allowedTables = map[string]bool{
	"ledger_outbox":    true,
	"order_outbox":     true,
	"matching_outbox":  true,
	"portfolio_outbox": true,
}

// Config configures a shared outbox Relay for one PostgreSQL outbox table.
type Config struct {
	Table           string
	WorkerID        string
	LeaseDuration   time.Duration
	MaxRetries      int
	BaseBackoff     time.Duration
	MaxBackoff      time.Duration
	DeadLetterTopic string
	BatchSize       int
}

func (c Config) withDefaults() Config {
	if c.WorkerID == "" {
		c.WorkerID = uuid.NewString()
	}
	if c.LeaseDuration <= 0 {
		c.LeaseDuration = 30 * time.Second
	}
	if c.MaxRetries <= 0 {
		c.MaxRetries = 15
	}
	if c.BaseBackoff <= 0 {
		c.BaseBackoff = time.Second
	}
	if c.MaxBackoff <= 0 {
		c.MaxBackoff = 60 * time.Second
	}
	if c.DeadLetterTopic == "" {
		c.DeadLetterTopic = "system.deadletter.events"
	}
	if c.BatchSize <= 0 {
		c.BatchSize = 50
	}
	return c
}

// Relay claims leased outbox rows safely across concurrent workers and publishes to Kafka.
type Relay struct {
	pool *pgxpool.Pool
	cfg  Config
}

// NewRelay constructs a validated Relay targeting a canonical TICKR outbox table.
func NewRelay(pool *pgxpool.Pool, cfg Config) (*Relay, error) {
	if pool == nil {
		return nil, fmt.Errorf("outbox postgres pool is required")
	}
	if !allowedTables[cfg.Table] {
		return nil, fmt.Errorf("unsupported outbox table %q", cfg.Table)
	}
	return &Relay{pool: pool, cfg: cfg.withDefaults()}, nil
}

type claimedRow struct {
	id         string
	eventID    string
	topic      string
	partKey    string
	eventType  string
	aggID      string
	payload    []byte
	retryCount int
}

func durationToMillis(d time.Duration) int64 {
	if ms := d.Milliseconds(); ms > 0 {
		return ms
	}
	return 1
}

func (r *Relay) execPostPublish(ctx context.Context, query string, args ...any) (int64, error) {
	dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	tag, err := r.pool.Exec(dbCtx, query, args...)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// PublishPending claims up to batchSize ready outbox rows under an exclusive lease, preserving
// strict FIFO ordering per partition_key, and publishes them to producer with bounded DLQ fallback.
func (r *Relay) PublishPending(ctx context.Context, producer *kafka.Producer, batchSize int) (int, error) {
	if producer == nil {
		return 0, nil
	}
	if batchSize <= 0 {
		batchSize = r.cfg.BatchSize
	}

	leaseMs := durationToMillis(r.cfg.LeaseDuration)
	claimQuery := fmt.Sprintf(`
		WITH candidates AS (
			SELECT o.id
			FROM %s o
			WHERE o.status IN ('PENDING', 'FAILED')
			  AND o.next_attempt_at <= NOW()
			  AND (o.locked_until IS NULL OR o.locked_until <= NOW())
			  AND o.retry_count < $2
			  AND NOT EXISTS (
				SELECT 1
				FROM %s prev
				WHERE prev.partition_key = o.partition_key
				  AND prev.status IN ('PENDING', 'FAILED')
				  AND prev.retry_count < $2
				  AND (prev.created_at, prev.id) < (o.created_at, o.id)
			  )
			ORDER BY o.created_at ASC, o.id ASC
			LIMIT $1
			FOR UPDATE SKIP LOCKED
		)
		UPDATE %s o
		SET locked_by = $3,
		    locked_until = NOW() + ($4 * INTERVAL '1 millisecond')
		FROM candidates c
		WHERE o.id = c.id
		RETURNING o.id, o.event_id, o.topic, o.partition_key, o.event_type, o.aggregate_id, o.payload, o.retry_count`,
		r.cfg.Table, r.cfg.Table, r.cfg.Table,
	)

	var claimed []claimedRow
	err := database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		rows, qErr := tx.Query(ctx, claimQuery, batchSize, r.cfg.MaxRetries, r.cfg.WorkerID, leaseMs)
		if qErr != nil {
			return qErr
		}
		defer rows.Close()
		for rows.Next() {
			var row claimedRow
			if sErr := rows.Scan(&row.id, &row.eventID, &row.topic, &row.partKey, &row.eventType, &row.aggID, &row.payload, &row.retryCount); sErr != nil {
				return sErr
			}
			claimed = append(claimed, row)
		}
		return rows.Err()
	})
	if err != nil {
		return 0, err
	}

	markPublishedSQL := fmt.Sprintf(`
		UPDATE %s
		SET status = 'PUBLISHED',
		    published_at = NOW(),
		    last_error = '',
		    locked_by = '',
		    locked_until = NULL
		WHERE id = $1 AND locked_by = $2`, r.cfg.Table)
	markRetrySQL := fmt.Sprintf(`
		UPDATE %s
		SET status = 'PENDING',
		    retry_count = retry_count + 1,
		    last_error = $3,
		    next_attempt_at = NOW() + ($4 * INTERVAL '1 millisecond'),
		    locked_by = '',
		    locked_until = NULL
		WHERE id = $1 AND locked_by = $2`, r.cfg.Table)
	markDeferSQL := fmt.Sprintf(`
		UPDATE %s
		SET status = 'PENDING',
		    last_error = $3,
		    next_attempt_at = NOW() + ($4 * INTERVAL '1 millisecond'),
		    locked_by = '',
		    locked_until = NULL
		WHERE id = $1 AND locked_by = $2`, r.cfg.Table)
	markDeadLetterSQL := fmt.Sprintf(`
		UPDATE %s
		SET status = 'DEAD_LETTER',
		    retry_count = retry_count + 1,
		    last_error = $3,
		    locked_by = '',
		    locked_until = NULL
		WHERE id = $1 AND locked_by = $2`, r.cfg.Table)

	published := 0
	for _, row := range claimed {
		var env events.Envelope
		if uErr := json.Unmarshal(row.payload, &env); uErr != nil {
			errMsg := uErr.Error()
			if dlqErr := r.sendToDLQ(ctx, producer, row, uErr); dlqErr != nil {
				errMsg = fmt.Sprintf("%s; dlq: %v", errMsg, dlqErr)
			}
			_, _ = r.execPostPublish(ctx, markDeadLetterSQL, row.id, r.cfg.WorkerID, errMsg)
			continue
		}
		if pErr := producer.Publish(ctx, row.topic, row.partKey, env); pErr != nil {
			nextAttempt := row.retryCount + 1
			if nextAttempt >= r.cfg.MaxRetries {
				if dlqErr := r.sendToDLQ(ctx, producer, row, pErr); dlqErr != nil {
					_, _ = r.execPostPublish(ctx, markDeferSQL, row.id, r.cfg.WorkerID, fmt.Sprintf("%s; dlq: %v", pErr.Error(), dlqErr), durationToMillis(r.cfg.MaxBackoff))
					continue
				}
				_, _ = r.execPostPublish(ctx, markDeadLetterSQL, row.id, r.cfg.WorkerID, pErr.Error())
				continue
			}
			delay := BackoffDuration(row.retryCount, r.cfg.BaseBackoff, r.cfg.MaxBackoff)
			_, _ = r.execPostPublish(ctx, markRetrySQL, row.id, r.cfg.WorkerID, pErr.Error(), durationToMillis(delay))
			continue
		}
		if affected, execErr := r.execPostPublish(ctx, markPublishedSQL, row.id, r.cfg.WorkerID); execErr == nil && affected == 1 {
			published++
		}
	}
	return published, nil
}

func (r *Relay) sendToDLQ(ctx context.Context, producer *kafka.Producer, row claimedRow, cause error) error {
	if producer == nil || r.cfg.DeadLetterTopic == "" {
		return nil
	}
	dlqEnv, err := events.NewEnvelope("system.deadletter.routed", "v1", row.aggID, "", row.eventID, "outbox-relay", map[string]any{
		"outbox_table":        r.cfg.Table,
		"original_topic":      row.topic,
		"original_key":        row.partKey,
		"original_event_id":   row.eventID,
		"original_event_type": row.eventType,
		"error":               cause.Error(),
		"raw_payload":         string(row.payload),
	})
	if err != nil {
		return err
	}
	dlqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return producer.Publish(dlqCtx, r.cfg.DeadLetterTopic, row.partKey, dlqEnv)
}

// Run polls PublishPending continuously on interval until ctx is cancelled.
func (r *Relay) Run(ctx context.Context, producer *kafka.Producer, interval time.Duration, log *slog.Logger) {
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
			// Each pass publishes at most one row per partition key, so drain until idle instead of
			// capping every key at one event per interval.
			for ctx.Err() == nil {
				n, err := r.PublishPending(ctx, producer, r.cfg.BatchSize)
				if err != nil && ctx.Err() == nil {
					log.Warn("outbox relay error", "table", r.cfg.Table, "error", err)
				}
				if err != nil || n == 0 {
					break
				}
			}
		}
	}
}

// BackoffDuration computes bounded exponential backoff for a zero-based retry count.
func BackoffDuration(retryCount int, base, maxBackoff time.Duration) time.Duration {
	if base <= 0 {
		base = time.Second
	}
	if maxBackoff <= 0 {
		maxBackoff = 60 * time.Second
	}
	if retryCount < 0 {
		retryCount = 0
	}
	shift := min(retryCount, 10)
	d := base << shift
	if d > maxBackoff || d <= 0 {
		return maxBackoff
	}
	return d
}

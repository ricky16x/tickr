// Package store persists idempotent notifications, processed event markers, and dead-letter audit entries.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"tickr/apps/trading-platform/notification-service/internal/domain"
	"tickr/pkg/database"
)

// PostgresStore owns authoritative notification state in tickr_trading.
type PostgresStore struct {
	pool *pgxpool.Pool
}

// NewPostgresStore creates a PostgresStore backed by pool.
func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

// ClaimNotification idempotently inserts or loads a (user_id, event_id, channel) notification.
// Returns inserted=true if newly created and ready for RabbitMQ dispatch.
func (s *PostgresStore) ClaimNotification(ctx context.Context, n domain.Notification) (domain.Notification, bool, error) {
	var out domain.Notification
	var inserted bool
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		id := uuid.NewString()
		now := time.Now().UTC()
		tag, err := tx.Exec(ctx, `
			INSERT INTO notifications (
				id, user_id, event_id, event_type, channel, title, body, severity, payload, delivery_status, created_at
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'QUEUED', $10)
			ON CONFLICT (user_id, event_id, channel) DO NOTHING`,
			id, n.UserID, n.EventID, n.EventType, n.Channel, n.Title, n.Body, n.Severity, n.Payload, now,
		)
		if err != nil {
			return err
		}
		inserted = tag.RowsAffected() > 0

		return tx.QueryRow(ctx, `
			SELECT id, user_id, event_id, event_type, channel, title, body, severity, payload,
			       delivery_status, attempts, last_error, created_at, sent_at
			FROM notifications
			WHERE user_id = $1 AND event_id = $2 AND channel = $3`,
			n.UserID, n.EventID, n.Channel,
		).Scan(
			&out.ID, &out.UserID, &out.EventID, &out.EventType, &out.Channel,
			&out.Title, &out.Body, &out.Severity, &out.Payload,
			&out.DeliveryStatus, &out.Attempts, &out.LastError, &out.CreatedAt, &out.SentAt,
		)
	})
	return out, inserted, err
}

// MarkDelivered transitions a notification from QUEUED/FAILED to SENT once, returning alreadySent=true on duplicate delivery.
func (s *PostgresStore) MarkDelivered(ctx context.Context, notificationID string) (domain.Notification, bool, error) {
	var out domain.Notification
	var alreadySent bool
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			SELECT id, user_id, event_id, event_type, channel, title, body, severity, payload,
			       delivery_status, attempts, last_error, created_at, sent_at
			FROM notifications
			WHERE id = $1
			FOR UPDATE`, notificationID,
		).Scan(
			&out.ID, &out.UserID, &out.EventID, &out.EventType, &out.Channel,
			&out.Title, &out.Body, &out.Severity, &out.Payload,
			&out.DeliveryStatus, &out.Attempts, &out.LastError, &out.CreatedAt, &out.SentAt,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("notification %s not found", notificationID)
		}
		if err != nil {
			return err
		}
		if out.DeliveryStatus == domain.StatusSent {
			alreadySent = true
			return nil
		}
		now := time.Now().UTC()
		if _, err := tx.Exec(ctx, `
			UPDATE notifications
			SET delivery_status = 'SENT', attempts = attempts + 1, last_error = '', sent_at = $2
			WHERE id = $1`, notificationID, now,
		); err != nil {
			return err
		}
		out.DeliveryStatus = domain.StatusSent
		out.Attempts++
		out.SentAt = &now
		return nil
	})
	return out, alreadySent, err
}

// MarkAttemptFailed records delivery failure before retry/DLQ routing.
func (s *PostgresStore) MarkAttemptFailed(ctx context.Context, notificationID, status, errMsg string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE notifications
		SET delivery_status = CASE WHEN delivery_status = 'SENT' THEN 'SENT' ELSE $2 END,
		    attempts = attempts + 1,
		    last_error = $3
		WHERE id = $1`, notificationID, status, errMsg,
	)
	return err
}

// ListUserNotifications returns paginated notifications for userID.
func (s *PostgresStore) ListUserNotifications(ctx context.Context, userID, channel string, limit int) ([]domain.Notification, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `
		SELECT id, user_id, event_id, event_type, channel, title, body, severity, payload,
		       delivery_status, attempts, last_error, created_at, sent_at
		FROM notifications
		WHERE user_id = $1`
	args := []any{userID}
	if channel != "" {
		args = append(args, channel)
		q += fmt.Sprintf(" AND channel = $%d", len(args))
	}
	args = append(args, limit)
	q += fmt.Sprintf(" ORDER BY created_at DESC LIMIT $%d", len(args))

	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.Notification, 0)
	for rows.Next() {
		var n domain.Notification
		if err := rows.Scan(
			&n.ID, &n.UserID, &n.EventID, &n.EventType, &n.Channel,
			&n.Title, &n.Body, &n.Severity, &n.Payload,
			&n.DeliveryStatus, &n.Attempts, &n.LastError, &n.CreatedAt, &n.SentAt,
		); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// RecordDeadLetter records dead-lettered notifications for auditability.
func (s *PostgresStore) RecordDeadLetter(ctx context.Context, transport, source, eventID, aggID, errMsg string, raw []byte) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO deadletter_records (id, transport, source_name, event_id, aggregate_id, error_message, raw_payload, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'PENDING')`,
		uuid.NewString(), transport, source, eventID, aggID, errMsg, string(raw),
	)
	return err
}

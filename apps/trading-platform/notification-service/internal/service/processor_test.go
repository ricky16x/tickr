package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"tickr/apps/trading-platform/notification-service/internal/domain"
	"tickr/apps/trading-platform/notification-service/internal/service"
	"tickr/apps/trading-platform/notification-service/internal/store"
	"tickr/pkg/database"
	"tickr/pkg/events"
	"tickr/pkg/logger"
	"tickr/pkg/rabbitmq"
	"tickr/pkg/testutil"
)

type memNotifStore struct {
	mu   sync.Mutex
	rows map[string]domain.Notification
}

func newMemNotifStore() *memNotifStore { return &memNotifStore{rows: make(map[string]domain.Notification)} }

func (m *memNotifStore) ClaimNotification(_ context.Context, n domain.Notification) (domain.Notification, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := n.UserID + ":" + n.EventID + ":" + n.Channel
	if existing, ok := m.rows[k]; ok {
		return existing, false, nil
	}
	n.ID = uuid.NewString()
	n.CreatedAt = time.Now().UTC()
	m.rows[k] = n
	return n, true, nil
}
func (m *memNotifStore) MarkDelivered(_ context.Context, id string) (domain.Notification, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, v := range m.rows {
		if v.ID == id {
			if v.DeliveryStatus == domain.StatusSent {
				return v, true, nil
			}
			now := time.Now().UTC()
			v.DeliveryStatus = domain.StatusSent
			v.Attempts++
			v.SentAt = &now
			m.rows[k] = v
			return v, false, nil
		}
	}
	return domain.Notification{}, false, errors.New("not found")
}
func (m *memNotifStore) MarkAttemptFailed(_ context.Context, id, status, errMsg string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, v := range m.rows {
		if v.ID == id {
			v.DeliveryStatus = status
			v.Attempts++
			v.LastError = errMsg
			m.rows[k] = v
		}
	}
	return nil
}
func (m *memNotifStore) ListUserNotifications(_ context.Context, userID, _ string, _ int) ([]domain.Notification, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []domain.Notification
	for _, v := range m.rows {
		if v.UserID == userID {
			out = append(out, v)
		}
	}
	return out, nil
}
func (m *memNotifStore) RecordDeadLetter(_ context.Context, _, _, _, _, _ string, _ []byte) error {
	return nil
}

type capturePub struct {
	mu   sync.Mutex
	jobs []struct {
		key string
		env events.Envelope
	}
}

func (c *capturePub) PublishWithOptions(_ context.Context, _ string, routingKey string, env events.Envelope, _ rabbitmq.PublishOptions) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.jobs = append(c.jobs, struct {
		key string
		env events.Envelope
	}{key: routingKey, env: env})
	return nil
}

type flakySender struct {
	failNext atomic.Bool
	sent     atomic.Int32
}

func (f *flakySender) Send(_ context.Context, _ domain.Notification) error {
	if f.failNext.Swap(false) {
		return errors.New("smtp timeout")
	}
	f.sent.Add(1)
	return nil
}

func TestNotificationMappingDispatchIdempotencyAndRetry(t *testing.T) {
	st := newMemNotifStore()
	pub := &capturePub{}
	sender := &flakySender{}
	proc := service.NewProcessor(st, pub, sender, sender, logger.New("notif-test", "info", io.Discard))

	env, _ := events.NewEnvelope("matching.order.filled", "v1", "ord-1", "c1", "", "matching-engine", map[string]any{
		"user_id":            "user-42",
		"order_id":           "ord-1",
		"instrument_id":      "NSE-SIM:TCS",
		"status":             "FILLED",
		"filled_quantity":    5,
		"remaining_quantity": 0,
	})

	if err := proc.HandleKafkaEvent(context.Background(), "trading.orders.updated", "NSE-SIM:TCS", env); err != nil {
		t.Fatalf("HandleKafkaEvent: %v", err)
	}
	if len(pub.jobs) != 2 {
		t.Fatalf("expected EMAIL + PUSH tasks for FILLED order, got %d", len(pub.jobs))
	}

	// Simulate transient delivery failure then retry + duplicate RabbitMQ task delivery
	sender.failNext.Store(true)
	if err := proc.HandleRabbitTask(context.Background(), pub.jobs[0].key, pub.jobs[0].env); err == nil {
		t.Fatal("expected failure on first attempt")
	}
	if err := proc.HandleRabbitTask(context.Background(), pub.jobs[0].key, pub.jobs[0].env); err != nil {
		t.Fatalf("retry delivery failed: %v", err)
	}
	if err := proc.HandleRabbitTask(context.Background(), pub.jobs[0].key, pub.jobs[0].env); err != nil {
		t.Fatalf("duplicate delivery failed: %v", err)
	}
	if sender.sent.Load() != 1 {
		t.Fatalf("expected exactly 1 delivery for notification despite retry+duplicate, got %d", sender.sent.Load())
	}
}

func TestPostgresNotificationPersistenceIdempotency(t *testing.T) {
	testutil.RequireIntegration(t)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	dsn := testutil.EnvOrDefault("TRADING_POSTGRES_DSN", "postgres://tickr:tickr_dev_password@localhost:5432/tickr_trading?sslmode=disable")
	pool, err := database.NewPostgresPool(ctx, database.PostgresConfig{DSN: dsn, MaxConns: 5})
	if err != nil {
		t.Fatalf("NewPostgresPool: %v", err)
	}
	defer pool.Close()

	st := store.NewPostgresStore(pool)
	pub := &capturePub{}
	sender := &flakySender{}
	proc := service.NewProcessor(st, pub, sender, sender, logger.New("notif-pg", "info", io.Discard))

	userID := "notif-u-" + uuid.NewString()
	env, _ := events.NewEnvelope("risk.alert", "v1", userID, "c1", "", "order-service", map[string]any{
		"user_id":  userID,
		"reason":   "insufficient funds",
		"severity": "WARNING",
	})
	if err := proc.HandleKafkaEvent(ctx, "trading.risk.alerts", userID, env); err != nil {
		t.Fatalf("HandleKafkaEvent: %v", err)
	}
	// Duplicate Kafka delivery must NOT enqueue duplicate jobs once SENT, or violate unique constraint
	if err := proc.HandleKafkaEvent(ctx, "trading.risk.alerts", userID, env); err != nil {
		t.Fatalf("duplicate HandleKafkaEvent: %v", err)
	}
	for _, job := range pub.jobs[:2] {
		if err := proc.HandleRabbitTask(ctx, job.key, job.env); err != nil {
			t.Fatalf("HandleRabbitTask: %v", err)
		}
	}
	rows, err := proc.ListNotifications(ctx, userID, "", 10)
	if err != nil || len(rows) != 2 {
		t.Fatalf("expected 2 persisted notifications, got %d err=%v", len(rows), err)
	}
	for _, r := range rows {
		if r.DeliveryStatus != domain.StatusSent {
			t.Fatalf("expected SENT status, got %+v", r)
		}
	}
}

func TestQueuedDuplicateSkippedAndDeadLetterTransitionsStatus(t *testing.T) {
	st := newMemNotifStore()
	pub := &capturePub{}
	sender := &flakySender{}
	proc := service.NewProcessor(st, pub, sender, sender, logger.New("notif-dlq-test", "info", io.Discard))

	env, _ := events.NewEnvelope("risk.alert", "v1", "user-9", "c1", "", "order-service", map[string]any{
		"user_id":  "user-9",
		"reason":   "margin limit",
		"severity": "WARNING",
	})
	if err := proc.HandleKafkaEvent(context.Background(), "trading.risk.alerts", "user-9", env); err != nil {
		t.Fatalf("first HandleKafkaEvent: %v", err)
	}
	if len(pub.jobs) != 2 {
		t.Fatalf("expected 2 queued jobs, got %d", len(pub.jobs))
	}
	// Redelivering Kafka event while notifications are still QUEUED must NOT double-enqueue RabbitMQ jobs.
	if err := proc.HandleKafkaEvent(context.Background(), "trading.risk.alerts", "user-9", env); err != nil {
		t.Fatalf("duplicate HandleKafkaEvent: %v", err)
	}
	if len(pub.jobs) != 2 {
		t.Fatalf("expected duplicate QUEUED event not to re-enqueue jobs, got %d", len(pub.jobs))
	}

	raw, err := json.Marshal(pub.jobs[0].env)
	if err != nil {
		t.Fatalf("marshal job env: %v", err)
	}
	proc.RecordDeadLetter(context.Background(), "RABBITMQ", pub.jobs[0].key, raw, errors.New("max retries exhausted"))

	var n domain.Notification
	_ = json.Unmarshal(pub.jobs[0].env.Payload, &n)
	if got := st.rows[n.UserID+":"+n.EventID+":"+n.Channel].DeliveryStatus; got != domain.StatusDeadLettered {
		t.Fatalf("expected DEAD_LETTERED status after RecordDeadLetter, got %s", got)
	}
}

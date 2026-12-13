// Package service coordinates notification persistence, RabbitMQ task dispatch,
// idempotent email/push delivery adapters, and failure recovery.
package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"tickr/apps/trading-platform/notification-service/internal/domain"
	"tickr/pkg/events"
	"tickr/pkg/rabbitmq"
)

// NotificationStore defines durable notification storage operations.
type NotificationStore interface {
	ClaimNotification(ctx context.Context, n domain.Notification) (domain.Notification, bool, error)
	MarkDelivered(ctx context.Context, notificationID string) (domain.Notification, bool, error)
	MarkAttemptFailed(ctx context.Context, notificationID, status, errMsg string) error
	ListUserNotifications(ctx context.Context, userID, channel string, limit int) ([]domain.Notification, error)
	RecordDeadLetter(ctx context.Context, transport, source, eventID, aggID, errMsg string, raw []byte) error
}

// DeliverySender delivers a single notification to a local or configured external provider.
type DeliverySender interface {
	Send(ctx context.Context, n domain.Notification) error
}

// LocalSender logs structured notification deliveries locally without requiring external credentials.
type LocalSender struct {
	log *slog.Logger
}

// NewLocalSender constructs a LocalSender.
func NewLocalSender(log *slog.Logger) *LocalSender {
	if log == nil {
		log = slog.Default()
	}
	return &LocalSender{log: log}
}

// Send records the simulated email/push dispatch in structured logs.
func (s *LocalSender) Send(_ context.Context, n domain.Notification) error {
	s.log.Info("dispatched user notification",
		"notification_id", n.ID,
		"user_id", n.UserID,
		"channel", n.Channel,
		"event_type", n.EventType,
		"severity", n.Severity,
		"title", n.Title,
	)
	return nil
}

// TaskPublisher publishes RabbitMQ background jobs with optional TTL.
type TaskPublisher interface {
	PublishWithOptions(ctx context.Context, exchange, routingKey string, env events.Envelope, opts rabbitmq.PublishOptions) error
}

type idLockEntry struct {
	mu   sync.Mutex
	refs int
}

// Processor orchestrates Kafka -> RabbitMQ dispatch and RabbitMQ -> DeliverySender execution.
type Processor struct {
	store     NotificationStore
	pub       TaskPublisher
	emailSend DeliverySender
	pushSend  DeliverySender
	log       *slog.Logger

	idLockMu sync.Mutex
	idLocks  map[string]*idLockEntry
}

func (p *Processor) acquireIDLock(id string) func() {
	p.idLockMu.Lock()
	if p.idLocks == nil {
		p.idLocks = make(map[string]*idLockEntry)
	}
	entry, ok := p.idLocks[id]
	if !ok {
		entry = &idLockEntry{}
		p.idLocks[id] = entry
	}
	entry.refs++
	p.idLockMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		p.idLockMu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(p.idLocks, id)
		}
		p.idLockMu.Unlock()
	}
}

// NewProcessor creates a notification Processor.
func NewProcessor(st NotificationStore, pub TaskPublisher, emailSend, pushSend DeliverySender, log *slog.Logger) *Processor {
	if log == nil {
		log = slog.Default()
	}
	if emailSend == nil {
		emailSend = NewLocalSender(log)
	}
	if pushSend == nil {
		pushSend = NewLocalSender(log)
	}
	return &Processor{
		store:     st,
		pub:       pub,
		emailSend: emailSend,
		pushSend:  pushSend,
		log:       log,
	}
}

// HandleKafkaEvent persists user notifications idempotently and schedules RabbitMQ email/push tasks.
func (p *Processor) HandleKafkaEvent(ctx context.Context, topic, _ string, env events.Envelope) error {
	// matching-engine and order-service both publish to the order topics. Only order-service events
	// reflect the persisted lifecycle; notifying on both would double every fill and report a
	// refused cancel as a rejected order.
	if env.ProducerID == "matching-engine" && strings.HasPrefix(topic, "trading.orders.") {
		return nil
	}
	items, err := domain.BuildFromDomainEvent(topic, env)
	if err != nil {
		return err
	}
	for _, n := range items {
		persisted, inserted, err := p.store.ClaimNotification(ctx, n)
		if err != nil {
			return err
		}
		if !inserted && persisted.DeliveryStatus != domain.StatusFailed {
			continue
		}
		if p.pub == nil {
			continue
		}
		routingKey := "notifications.push"
		if persisted.Channel == domain.ChannelEmail {
			routingKey = "notifications.email"
		}
		jobEnv, err := events.NewEnvelope("notification.deliver", "v1", persisted.ID, env.CorrelationID, env.EventID, "notification-service", persisted)
		if err != nil {
			return err
		}
		if err := p.pub.PublishWithOptions(ctx, "tickr.tasks", routingKey, jobEnv, rabbitmq.PublishOptions{
			Expiration: 24 * time.Hour,
		}); err != nil {
			_ = p.store.MarkAttemptFailed(ctx, persisted.ID, domain.StatusFailed, err.Error())
			return fmt.Errorf("enqueue %s: %w", routingKey, err)
		}
	}
	return nil
}

// HandleRabbitTask delivers one notification job idempotently, retrying failures via RabbitMQ DLX policies.
func (p *Processor) HandleRabbitTask(ctx context.Context, queue string, env events.Envelope) error {
	var n domain.Notification
	if err := json.Unmarshal(env.Payload, &n); err != nil {
		return fmt.Errorf("decode notification task from %s: %w", queue, err)
	}
	if n.ID == "" {
		return fmt.Errorf("missing notification ID in queue %s", queue)
	}

	unlock := p.acquireIDLock(n.ID)
	defer unlock()

	// Verify durable status before sending; return store errors instead of blindly sending duplicates.
	claimed, _, err := p.store.ClaimNotification(ctx, n)
	if err != nil {
		return err
	}
	if claimed.DeliveryStatus == domain.StatusSent || claimed.DeliveryStatus == domain.StatusDeadLettered {
		return nil
	}

	sender := p.pushSend
	if n.Channel == domain.ChannelEmail || queue == "notifications.email" {
		sender = p.emailSend
	}
	if err := sender.Send(ctx, n); err != nil {
		_ = p.store.MarkAttemptFailed(ctx, n.ID, domain.StatusFailed, err.Error())
		return err
	}

	_, _, err = p.store.MarkDelivered(ctx, n.ID)
	return err
}

// ListNotifications returns persisted notifications for userID.
func (p *Processor) ListNotifications(ctx context.Context, userID, channel string, limit int) ([]domain.Notification, error) {
	return p.store.ListUserNotifications(ctx, userID, channel, limit)
}

// RecordDeadLetter stores failed transport deliveries into deadletter_records and updates notification status.
func (p *Processor) RecordDeadLetter(ctx context.Context, transport, source string, raw []byte, cause error) {
	if p.store == nil || cause == nil {
		return
	}
	var eventID, aggID string
	var env events.Envelope
	if json.Unmarshal(raw, &env) == nil {
		eventID = env.EventID
		aggID = env.AggregateID
		var notif domain.Notification
		if len(env.Payload) > 0 && json.Unmarshal(env.Payload, &notif) == nil && notif.ID != "" {
			_ = p.store.MarkAttemptFailed(ctx, notif.ID, domain.StatusDeadLettered, cause.Error())
		}
	}
	_ = p.store.RecordDeadLetter(ctx, transport, source, eventID, aggID, cause.Error(), raw)
}

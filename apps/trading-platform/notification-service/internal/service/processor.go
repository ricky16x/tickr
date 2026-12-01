// Package service coordinates notification persistence, RabbitMQ task dispatch,
// idempotent email/push delivery adapters, and failure recovery.
package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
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

// Processor orchestrates Kafka -> RabbitMQ dispatch and RabbitMQ -> DeliverySender execution.
type Processor struct {
	store      NotificationStore
	pub        TaskPublisher
	emailSend  DeliverySender
	pushSend   DeliverySender
	log        *slog.Logger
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
	items, err := domain.BuildFromDomainEvent(topic, env)
	if err != nil {
		return err
	}
	for _, n := range items {
		persisted, inserted, err := p.store.ClaimNotification(ctx, n)
		if err != nil {
			return err
		}
		if !inserted && persisted.DeliveryStatus == domain.StatusSent {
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

	// Mark delivered first under lock OR verify status; on adapter failure, do NOT mark SENT!
	// Using a read-via-ClaimNotification or explicit Send before MarkDelivered guarantees failed deliveries never mark SENT.
	claimed, _, err := p.store.ClaimNotification(ctx, n)
	if err == nil && claimed.DeliveryStatus == domain.StatusSent {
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

// RecordDeadLetter stores failed transport deliveries into deadletter_records.
func (p *Processor) RecordDeadLetter(ctx context.Context, transport, source string, raw []byte, cause error) {
	if p.store == nil || cause == nil {
		return
	}
	_ = p.store.RecordDeadLetter(ctx, transport, source, "", "", cause.Error(), raw)
}

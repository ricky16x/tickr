// Package rabbitmq provides publisher-confirmed AMQP publishing and manual-ack worker pools.
package rabbitmq

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
	"tickr/pkg/events"
)

// Config configures RabbitMQ connections and worker concurrency.
type Config struct {
	URL            string
	Prefetch       int
	ConfirmTimeout time.Duration
}

// Publisher publishes persistent event envelopes with publisher confirms enabled.
type Publisher struct {
	conn           *amqp.Connection
	ch             *amqp.Channel
	confirms       <-chan amqp.Confirmation
	confirmTimeout time.Duration
	mu             sync.Mutex
}

// NewPublisher connects to RabbitMQ and enables publisher confirms.
func NewPublisher(cfg Config) (*Publisher, error) {
	if cfg.URL == "" {
		return nil, fmt.Errorf("rabbitmq URL is required")
	}
	conn, err := amqp.Dial(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("dial rabbitmq: %w", err)
	}
	ch, err := conn.Channel()
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("open rabbitmq channel: %w", err)
	}
	if err := ch.Confirm(false); err != nil {
		_ = ch.Close()
		_ = conn.Close()
		return nil, fmt.Errorf("enable publisher confirms: %w", err)
	}
	confirms := ch.NotifyPublish(make(chan amqp.Confirmation, 1))
	timeout := cfg.ConfirmTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &Publisher{
		conn:           conn,
		ch:             ch,
		confirms:       confirms,
		confirmTimeout: timeout,
	}, nil
}

// Publish sends a persistent JSON envelope and waits for broker confirmation.
func (p *Publisher) Publish(ctx context.Context, exchange, routingKey string, env events.Envelope) error {
	raw, err := env.Marshal()
	if err != nil {
		return fmt.Errorf("marshal envelope: %w", err)
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if err := p.ch.PublishWithContext(ctx, exchange, routingKey, false, false, amqp.Publishing{
		ContentType:  "application/json",
		DeliveryMode: amqp.Persistent,
		MessageId:    env.EventID,
		Timestamp:    env.EventTimestamp,
		Body:         raw,
	}); err != nil {
		return fmt.Errorf("publish rabbitmq message: %w", err)
	}

	timer := time.NewTimer(p.confirmTimeout)
	defer timer.Stop()

	select {
	case conf, ok := <-p.confirms:
		if !ok {
			return fmt.Errorf("rabbitmq confirm channel closed")
		}
		if !conf.Ack {
			return fmt.Errorf("rabbitmq broker nacked published message")
		}
		return nil
	case <-timer.C:
		return fmt.Errorf("timed out waiting for rabbitmq publisher confirm")
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close closes the publisher channel and connection.
func (p *Publisher) Close() error {
	var firstErr error
	if p.ch != nil {
		firstErr = p.ch.Close()
	}
	if p.conn != nil {
		if err := p.conn.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// DeliveryHandler processes an envelope delivered from a RabbitMQ queue.
// Returning an error causes Nack(requeue=false) so the message moves to the DLX.
type DeliveryHandler func(ctx context.Context, env events.Envelope) error

// WorkerPool consumes a durable queue with manual acknowledgements and bounded worker concurrency.
type WorkerPool struct {
	conn     *amqp.Connection
	ch       *amqp.Channel
	queue    string
	workers  int
	log      *slog.Logger
}

// NewWorkerPool connects to RabbitMQ and configures QoS prefetch on the target queue.
func NewWorkerPool(cfg Config, queue string, workers int, log *slog.Logger) (*WorkerPool, error) {
	if cfg.URL == "" {
		return nil, fmt.Errorf("rabbitmq URL is required")
	}
	if queue == "" {
		return nil, fmt.Errorf("queue name is required")
	}
	prefetch := cfg.Prefetch
	if prefetch <= 0 {
		prefetch = 16
	}
	if workers <= 0 {
		workers = 4
	}
	if log == nil {
		log = slog.Default()
	}

	conn, err := amqp.Dial(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("dial rabbitmq: %w", err)
	}
	ch, err := conn.Channel()
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("open rabbitmq channel: %w", err)
	}
	if err := ch.Qos(prefetch, 0, false); err != nil {
		_ = ch.Close()
		_ = conn.Close()
		return nil, fmt.Errorf("set rabbitmq QoS: %w", err)
	}

	return &WorkerPool{
		conn:    conn,
		ch:      ch,
		queue:   queue,
		workers: workers,
		log:     log,
	}, nil
}

// Run consumes messages from the queue using manual acks until ctx is cancelled.
func (w *WorkerPool) Run(ctx context.Context, handler DeliveryHandler) error {
	if handler == nil {
		return fmt.Errorf("rabbitmq handler must not be nil")
	}

	deliveries, err := w.ch.Consume(w.queue, "", false, false, false, false, nil)
	if err != nil {
		return fmt.Errorf("consume queue %s: %w", w.queue, err)
	}

	jobs := make(chan amqp.Delivery, w.workers*2)
	var wg sync.WaitGroup
	for i := 0; i < w.workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for d := range jobs {
				w.handleDelivery(ctx, d, handler)
			}
		}()
	}

	defer func() {
		close(jobs)
		wg.Wait()
		_ = w.ch.Close()
		_ = w.conn.Close()
	}()

	for {
		select {
		case <-ctx.Done():
			return nil
		case d, ok := <-deliveries:
			if !ok {
				return nil
			}
			select {
			case jobs <- d:
			case <-ctx.Done():
				_ = d.Nack(false, true)
				return nil
			}
		}
	}
}

func (w *WorkerPool) handleDelivery(ctx context.Context, d amqp.Delivery, handler DeliveryHandler) {
	env, err := events.UnmarshalEnvelope(d.Body)
	if err != nil {
		w.log.Error("invalid rabbitmq envelope; routing to dlx", "queue", w.queue, "error", err)
		_ = d.Nack(false, false)
		return
	}
	if err := handler(ctx, env); err != nil {
		w.log.Error("rabbitmq worker failed; routing to dlx", "queue", w.queue, "event_id", env.EventID, "error", err)
		_ = d.Nack(false, false)
		return
	}
	if err := d.Ack(false); err != nil {
		w.log.Warn("rabbitmq ack failed", "queue", w.queue, "event_id", env.EventID, "error", err)
	}
}

// Package rabbitmq provides publisher-confirmed AMQP publishing and manual-ack worker pools.
package rabbitmq

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
	"tickr/pkg/events"
)

// DeadLetterCallback is invoked right before a failing message is rejected to the DLX.
type DeadLetterCallback func(ctx context.Context, queue string, raw []byte, cause error)

// Config configures RabbitMQ connections and worker concurrency.
type Config struct {
	URL            string
	Prefetch       int
	ConfirmTimeout time.Duration
	RetryAttempts  int
	RetryBackoff   time.Duration
	OnDeadLetter   DeadLetterCallback
}

// PublishOptions configures per-message TTL and headers.
type PublishOptions struct {
	Expiration time.Duration
	Headers    map[string]any
}

// Publisher publishes persistent event envelopes with publisher confirms enabled,
// transparently redialing when the broker connection or channel was lost.
type Publisher struct {
	url            string
	conn           *amqp.Connection
	ch             *amqp.Channel
	confirmTimeout time.Duration
	closed         bool
	mu             sync.Mutex
}

// NewPublisher connects to RabbitMQ and enables publisher confirms.
func NewPublisher(cfg Config) (*Publisher, error) {
	if cfg.URL == "" {
		return nil, fmt.Errorf("rabbitmq URL is required")
	}
	timeout := cfg.ConfirmTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	p := &Publisher{url: cfg.URL, confirmTimeout: timeout}
	if err := p.connectLocked(); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *Publisher) connectLocked() error {
	if p.conn != nil {
		_ = p.conn.Close()
	}
	p.conn, p.ch = nil, nil
	conn, err := amqp.Dial(p.url)
	if err != nil {
		return fmt.Errorf("dial rabbitmq: %w", err)
	}
	ch, err := conn.Channel()
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("open rabbitmq channel: %w", err)
	}
	if err := ch.Confirm(false); err != nil {
		_ = conn.Close()
		return fmt.Errorf("enable publisher confirms: %w", err)
	}
	p.conn, p.ch = conn, ch
	return nil
}

// Publish sends a persistent JSON envelope and waits for broker confirmation.
func (p *Publisher) Publish(ctx context.Context, exchange, routingKey string, env events.Envelope) error {
	return p.PublishWithOptions(ctx, exchange, routingKey, env, PublishOptions{})
}

// PublishWithOptions sends a persistent JSON envelope with optional TTL and headers, awaiting broker confirmation.
func (p *Publisher) PublishWithOptions(ctx context.Context, exchange, routingKey string, env events.Envelope, opts PublishOptions) error {
	if p == nil {
		return fmt.Errorf("rabbitmq publisher is nil")
	}
	raw, err := env.Marshal()
	if err != nil {
		return fmt.Errorf("marshal envelope: %w", err)
	}

	pub := amqp.Publishing{
		ContentType:  "application/json",
		DeliveryMode: amqp.Persistent,
		MessageId:    env.EventID,
		Timestamp:    env.EventTimestamp,
		Body:         raw,
	}
	if opts.Expiration > 0 {
		pub.Expiration = strconv.FormatInt(opts.Expiration.Milliseconds(), 10)
	}
	if len(opts.Headers) > 0 {
		pub.Headers = amqp.Table(opts.Headers)
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if p.closed {
		return fmt.Errorf("rabbitmq publisher is closed")
	}
	if p.ch == nil || p.ch.IsClosed() || p.conn.IsClosed() {
		if err := p.connectLocked(); err != nil {
			return err
		}
	}

	// The deferred confirmation is tied to this message's delivery tag, so a confirm arriving after
	// a timeout can never be mistaken for the next message's.
	confirm, err := p.ch.PublishWithDeferredConfirmWithContext(ctx, exchange, routingKey, false, false, pub)
	if err != nil {
		return fmt.Errorf("publish rabbitmq message: %w", err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, p.confirmTimeout)
	defer cancel()
	acked, err := confirm.WaitContext(waitCtx)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("timed out waiting for rabbitmq publisher confirm")
	}
	if !acked {
		return fmt.Errorf("rabbitmq broker nacked published message")
	}
	return nil
}

// Close closes the publisher channel and connection.
func (p *Publisher) Close() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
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
	url           string
	prefetch      int
	conn          *amqp.Connection
	ch            *amqp.Channel
	queue         string
	workers       int
	retryAttempts int
	retryBackoff  time.Duration
	onDeadLetter  DeadLetterCallback
	log           *slog.Logger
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
	retryAttempts := cfg.RetryAttempts
	if retryAttempts <= 0 {
		retryAttempts = 1
	}
	retryBackoff := cfg.RetryBackoff
	if retryBackoff <= 0 {
		retryBackoff = 100 * time.Millisecond
	}
	if log == nil {
		log = slog.Default()
	}

	w := &WorkerPool{
		url:           cfg.URL,
		prefetch:      prefetch,
		queue:         queue,
		workers:       workers,
		retryAttempts: retryAttempts,
		retryBackoff:  retryBackoff,
		onDeadLetter:  cfg.OnDeadLetter,
		log:           log,
	}
	if err := w.connect(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *WorkerPool) connect() error {
	conn, err := amqp.Dial(w.url)
	if err != nil {
		return fmt.Errorf("dial rabbitmq: %w", err)
	}
	ch, err := conn.Channel()
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("open rabbitmq channel: %w", err)
	}
	if err := ch.Qos(w.prefetch, 0, false); err != nil {
		_ = conn.Close()
		return fmt.Errorf("set rabbitmq QoS: %w", err)
	}
	w.conn, w.ch = conn, ch
	return nil
}

// Run consumes messages from the queue using manual acks until ctx is cancelled,
// reconnecting with backoff whenever the broker drops the connection or channel.
func (w *WorkerPool) Run(ctx context.Context, handler DeliveryHandler) error {
	if handler == nil {
		return fmt.Errorf("rabbitmq handler must not be nil")
	}

	if err := w.consume(ctx, handler); err != nil {
		_ = w.conn.Close()
		return err
	}
	const minBackoff, maxBackoff = 500 * time.Millisecond, 15 * time.Second
	backoff := minBackoff
	for ctx.Err() == nil {
		w.log.Warn("rabbitmq consumer disconnected; reconnecting", "queue", w.queue, "backoff", backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
		if err := w.connect(); err != nil {
			w.log.Warn("rabbitmq reconnect failed", "queue", w.queue, "error", err)
			continue
		}
		started := time.Now()
		if err := w.consume(ctx, handler); err != nil {
			_ = w.conn.Close()
			w.log.Warn("rabbitmq consume failed", "queue", w.queue, "error", err)
			continue
		}
		if time.Since(started) > maxBackoff {
			backoff = minBackoff
		}
	}
	return nil
}

// consume processes deliveries on the current channel until it closes or ctx is cancelled.
func (w *WorkerPool) consume(ctx context.Context, handler DeliveryHandler) error {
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
		if w.onDeadLetter != nil {
			w.onDeadLetter(ctx, w.queue, d.Body, err)
		}
		_ = d.Nack(false, false)
		return
	}
	if err := executeWithRetry(ctx, w.retryAttempts, w.retryBackoff, func() error {
		return handler(ctx, env)
	}); err != nil {
		if ctx.Err() != nil {
			// Graceful shutdown interrupted processing: requeue so work is not prematurely dead-lettered.
			_ = d.Nack(false, true)
			return
		}
		w.log.Error("rabbitmq worker failed after retries; routing to dlx",
			"queue", w.queue,
			"event_id", env.EventID,
			"attempts", w.retryAttempts,
			"error", err,
		)
		if w.onDeadLetter != nil {
			w.onDeadLetter(ctx, w.queue, d.Body, err)
		}
		_ = d.Nack(false, false)
		return
	}
	if err := d.Ack(false); err != nil {
		w.log.Warn("rabbitmq ack failed", "queue", w.queue, "event_id", env.EventID, "error", err)
	}
}

func executeWithRetry(ctx context.Context, maxAttempts int, baseBackoff time.Duration, fn func() error) error {
	if maxAttempts <= 0 {
		maxAttempts = 1
	}
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := fn(); err == nil {
			return nil
		} else {
			lastErr = err
		}
		if attempt == maxAttempts-1 {
			break
		}
		backoff := min(baseBackoff<<min(attempt, 5), 2*time.Second)
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return lastErr
}

// RedriveQueue safely moves up to maxMessages from a DLQ back onto a target exchange/routing key
// using publisher confirms before acknowledging each DLQ entry.
func RedriveQueue(ctx context.Context, cfg Config, dlqQueue, targetExchange, routingKey string, maxMessages int) (int, error) {
	if cfg.URL == "" || dlqQueue == "" || targetExchange == "" || routingKey == "" {
		return 0, fmt.Errorf("rabbitmq URL, dlqQueue, targetExchange, and routingKey are required")
	}
	if maxMessages <= 0 {
		maxMessages = 100
	}
	pub, err := NewPublisher(cfg)
	if err != nil {
		return 0, err
	}
	defer func() { _ = pub.Close() }()

	ch, err := pub.conn.Channel()
	if err != nil {
		return 0, fmt.Errorf("open redrive consumer channel: %w", err)
	}
	defer func() { _ = ch.Close() }()

	moved := 0
	for moved < maxMessages {
		if err := ctx.Err(); err != nil {
			return moved, err
		}
		msg, ok, err := ch.Get(dlqQueue, false)
		if err != nil {
			return moved, fmt.Errorf("get from dlq %s: %w", dlqQueue, err)
		}
		if !ok {
			break
		}
		env, uErr := events.UnmarshalEnvelope(msg.Body)
		if uErr != nil {
			_ = msg.Nack(false, false)
			continue
		}
		if err := pub.Publish(ctx, targetExchange, routingKey, env); err != nil {
			_ = msg.Nack(false, true)
			return moved, fmt.Errorf("republish dlq event %s: %w", env.EventID, err)
		}
		if err := msg.Ack(false); err != nil {
			return moved, fmt.Errorf("ack dlq event %s: %w", env.EventID, err)
		}
		moved++
	}
	return moved, nil
}

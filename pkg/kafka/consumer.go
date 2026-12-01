package kafka

import (
	"context"
	"fmt"
	"hash/fnv"
	"log/slog"
	"strings"
	"sync"
	"time"

	"tickr/pkg/events"
	"github.com/twmb/franz-go/pkg/kgo"
)

// DeadLetterHook is invoked when a consumer record fails decoding or exhausts retries.
type DeadLetterHook func(ctx context.Context, topic, key string, raw []byte, cause error)

// ConsumerConfig configures a sharded bounded-worker Kafka consumer group.
type ConsumerConfig struct {
	Brokers            []string
	GroupID            string
	ClientID           string
	Topics             []string
	Workers            int
	QueueSize          int
	StartAtEarliest    bool
	MaxRetries         int
	RetryBackoff       time.Duration
	DeadLetterTopic    string
	DeadLetterProducer *Producer
	OnDeadLetter       DeadLetterHook
}

// Handler processes a decoded domain event envelope.
type Handler func(ctx context.Context, topic, key string, env events.Envelope) error

// Consumer runs a Kafka consumer group using key-sharded bounded workers and manual commits.
type Consumer struct {
	client             *kgo.Client
	workers            int
	queueSize          int
	maxRetries         int
	retryBackoff       time.Duration
	deadLetterTopic    string
	deadLetterProducer *Producer
	onDeadLetter       DeadLetterHook
	log                *slog.Logger
}

// NewConsumer initializes a Kafka consumer with auto-commit disabled.
func NewConsumer(cfg ConsumerConfig, log *slog.Logger) (*Consumer, error) {
	if len(cfg.Brokers) == 0 {
		return nil, fmt.Errorf("at least one kafka broker is required")
	}
	if strings.TrimSpace(cfg.GroupID) == "" {
		return nil, fmt.Errorf("kafka consumer group ID is required")
	}
	if len(cfg.Topics) == 0 {
		return nil, fmt.Errorf("at least one kafka topic is required")
	}
	workers := cfg.Workers
	if workers <= 0 {
		workers = 4
	}
	queueSize := cfg.QueueSize
	if queueSize <= 0 {
		queueSize = 64
	}
	if log == nil {
		log = slog.Default()
	}

	opts := []kgo.Opt{
		kgo.SeedBrokers(cfg.Brokers...),
		kgo.ConsumerGroup(cfg.GroupID),
		kgo.ConsumeTopics(cfg.Topics...),
		kgo.DisableAutoCommit(),
		kgo.BlockRebalanceOnPoll(),
	}
	if strings.TrimSpace(cfg.ClientID) != "" {
		opts = append(opts, kgo.ClientID(cfg.ClientID))
	}
	if cfg.StartAtEarliest {
		opts = append(opts, kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	}

	client, err := kgo.NewClient(opts...)
	if err != nil {
		return nil, fmt.Errorf("create kafka consumer: %w", err)
	}
	maxRetries := cfg.MaxRetries
	if maxRetries <= 0 {
		maxRetries = 1
	}
	retryBackoff := cfg.RetryBackoff
	if retryBackoff <= 0 {
		retryBackoff = 100 * time.Millisecond
	}
	dlqTopic := strings.TrimSpace(cfg.DeadLetterTopic)
	if dlqTopic == "" {
		dlqTopic = "system.deadletter.events"
	}
	return &Consumer{
		client:             client,
		workers:            workers,
		queueSize:          queueSize,
		maxRetries:         maxRetries,
		retryBackoff:       retryBackoff,
		deadLetterTopic:    dlqTopic,
		deadLetterProducer: cfg.DeadLetterProducer,
		onDeadLetter:       cfg.OnDeadLetter,
		log:                log,
	}, nil
}

// Run polls Kafka records and dispatches them across sharded workers until ctx is cancelled.
func (c *Consumer) Run(ctx context.Context, handler Handler) error {
	if handler == nil {
		return fmt.Errorf("kafka handler must not be nil")
	}

	shards := make([]chan *kgo.Record, c.workers)
	var wg sync.WaitGroup
	for i := 0; i < c.workers; i++ {
		ch := make(chan *kgo.Record, c.queueSize)
		shards[i] = ch
		wg.Add(1)
		go func(queue <-chan *kgo.Record) {
			defer wg.Done()
			for rec := range queue {
				c.processRecord(ctx, rec, handler)
			}
		}(ch)
	}

	defer func() {
		for _, ch := range shards {
			close(ch)
		}
		wg.Wait()
		c.client.AllowRebalance()
		c.client.Close()
	}()

	for {
		fetches := c.client.PollFetches(ctx)
		if ctx.Err() != nil {
			c.client.AllowRebalance()
			return nil
		}
		if errs := fetches.Errors(); len(errs) > 0 {
			for _, fe := range errs {
				c.log.Warn("kafka fetch error", "topic", fe.Topic, "partition", fe.Partition, "error", fe.Err)
			}
		}

		fetches.EachRecord(func(rec *kgo.Record) {
			idx := shardIndex(rec.Key, c.workers)
			select {
			case shards[idx] <- rec:
			case <-ctx.Done():
			}
		})
		c.client.AllowRebalance()

		if ctx.Err() != nil {
			return nil
		}
	}
}

func (c *Consumer) processRecord(ctx context.Context, rec *kgo.Record, handler Handler) {
	env, err := events.UnmarshalEnvelope(rec.Value)
	if err != nil {
		c.log.Error("invalid kafka event envelope; routing to dead-letter", "topic", rec.Topic, "offset", rec.Offset, "error", err)
		if c.routeDeadLetter(ctx, rec.Topic, string(rec.Key), rec.Value, nil, err) {
			if commitErr := c.client.CommitRecords(context.Background(), rec); commitErr != nil {
				c.log.Warn("kafka commit after dlq failed", "topic", rec.Topic, "offset", rec.Offset, "error", commitErr)
			}
		}
		return
	}

	if err := executeWithRetry(ctx, c.maxRetries, c.retryBackoff, func() error {
		return handler(ctx, rec.Topic, string(rec.Key), env)
	}); err != nil {
		if ctx.Err() != nil {
			// Shutdown aborted processing; leave offset uncommitted for replay on restart.
			return
		}
		c.log.Error("kafka handler failed after retries",
			"topic", rec.Topic,
			"event_id", env.EventID,
			"attempts", c.maxRetries,
			"error", err,
		)
		if c.routeDeadLetter(ctx, rec.Topic, string(rec.Key), rec.Value, &env, err) {
			if commitErr := c.client.CommitRecords(context.Background(), rec); commitErr != nil {
				c.log.Warn("kafka commit after dlq failed", "topic", rec.Topic, "offset", rec.Offset, "error", commitErr)
			}
		}
		return
	}

	if err := c.client.CommitRecords(context.Background(), rec); err != nil {
		c.log.Warn("kafka commit failed", "topic", rec.Topic, "offset", rec.Offset, "error", err)
	}
}

func (c *Consumer) routeDeadLetter(ctx context.Context, origTopic, origKey string, raw []byte, origEnv *events.Envelope, cause error) bool {
	if c.onDeadLetter != nil {
		c.onDeadLetter(ctx, origTopic, origKey, raw, cause)
	}
	if c.deadLetterProducer == nil {
		// No DLQ producer configured: commit only if caller handles DLQ synchronously via hook, else leave uncommitted.
		return c.onDeadLetter != nil
	}

	aggID := origTopic
	corrID := ""
	causID := ""
	origEventID := ""
	origEventType := ""
	if origEnv != nil {
		if origEnv.AggregateID != "" {
			aggID = origEnv.AggregateID
		}
		corrID = origEnv.CorrelationID
		causID = origEnv.EventID
		origEventID = origEnv.EventID
		origEventType = origEnv.EventType
	}
	dlqEnv, err := events.NewEnvelope("system.deadletter.routed", "v1", aggID, corrID, causID, "kafka-consumer-dlq", map[string]any{
		"original_topic":      origTopic,
		"original_key":        origKey,
		"original_event_id":   origEventID,
		"original_event_type": origEventType,
		"error":               cause.Error(),
		"raw_payload":         string(raw),
	})
	if err != nil {
		c.log.Error("failed constructing dead-letter envelope", "topic", origTopic, "error", err)
		return false
	}
	pubCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	partKey := origKey
	if partKey == "" {
		partKey = aggID
	}
	if err := c.deadLetterProducer.Publish(pubCtx, c.deadLetterTopic, partKey, dlqEnv); err != nil {
		c.log.Error("failed publishing to system.deadletter.events", "topic", origTopic, "error", err)
		return false
	}
	return true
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

func shardIndex(key []byte, workers int) int {
	if len(key) == 0 || workers <= 1 {
		return 0
	}
	h := fnv.New32a()
	_, _ = h.Write(key)
	return int(h.Sum32() % uint32(workers))
}

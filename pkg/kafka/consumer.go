package kafka

import (
	"context"
	"fmt"
	"hash/fnv"
	"log/slog"
	"strings"
	"sync"

	"tickr/pkg/events"
	"github.com/twmb/franz-go/pkg/kgo"
)

// ConsumerConfig configures a sharded bounded-worker Kafka consumer group.
type ConsumerConfig struct {
	Brokers        []string
	GroupID        string
	ClientID       string
	Topics         []string
	Workers        int
	QueueSize      int
	StartAtEarliest bool
}

// Handler processes a decoded domain event envelope.
type Handler func(ctx context.Context, topic, key string, env events.Envelope) error

// Consumer runs a Kafka consumer group using key-sharded bounded workers and manual commits.
type Consumer struct {
	client    *kgo.Client
	workers   int
	queueSize int
	log       *slog.Logger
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
	return &Consumer{
		client:    client,
		workers:   workers,
		queueSize: queueSize,
		log:       log,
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
		c.log.Error("invalid kafka event envelope", "topic", rec.Topic, "offset", rec.Offset, "error", err)
		return
	}
	if err := handler(ctx, rec.Topic, string(rec.Key), env); err != nil {
		c.log.Error("kafka handler failed", "topic", rec.Topic, "event_id", env.EventID, "error", err)
		return
	}
	if err := c.client.CommitRecords(context.Background(), rec); err != nil {
		c.log.Warn("kafka commit failed", "topic", rec.Topic, "offset", rec.Offset, "error", err)
	}
}

func shardIndex(key []byte, workers int) int {
	if len(key) == 0 || workers <= 1 {
		return 0
	}
	h := fnv.New32a()
	_, _ = h.Write(key)
	return int(h.Sum32() % uint32(workers))
}

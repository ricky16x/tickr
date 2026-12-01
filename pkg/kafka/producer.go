// Package kafka provides Kafka producer and bounded worker-pool consumer infrastructure.
package kafka

import (
	"context"
	"fmt"
	"strings"
	"time"

	"tickr/pkg/events"
	"github.com/twmb/franz-go/pkg/kgo"
)

// ProducerConfig configures a Kafka producer.
type ProducerConfig struct {
	Brokers        []string
	ClientID       string
	RequestTimeout time.Duration
}

// Producer publishes versioned TICKR event envelopes to Kafka.
type Producer struct {
	client *kgo.Client
}

// NewProducer creates a Kafka producer with All-ISR acks and key-based partitioning.
func NewProducer(cfg ProducerConfig) (*Producer, error) {
	if len(cfg.Brokers) == 0 {
		return nil, fmt.Errorf("at least one kafka broker is required")
	}
	clientID := cfg.ClientID
	if strings.TrimSpace(clientID) == "" {
		clientID = "tickr-producer"
	}
	reqTimeout := cfg.RequestTimeout
	if reqTimeout <= 0 {
		reqTimeout = 10 * time.Second
	}

	client, err := kgo.NewClient(
		kgo.SeedBrokers(cfg.Brokers...),
		kgo.ClientID(clientID),
		kgo.RequiredAcks(kgo.AllISRAcks()),
		kgo.ProduceRequestTimeout(reqTimeout),
		kgo.RecordPartitioner(kgo.StickyKeyPartitioner(nil)),
	)
	if err != nil {
		return nil, fmt.Errorf("create kafka producer: %w", err)
	}
	return &Producer{client: client}, nil
}

// Ping verifies broker metadata reachability.
func (p *Producer) Ping(ctx context.Context) error {
	if p == nil || p.client == nil {
		return fmt.Errorf("kafka producer is nil")
	}
	return p.client.Ping(ctx)
}

// Publish validates, marshals, and synchronously produces a versioned event envelope.
func (p *Producer) Publish(ctx context.Context, topic, key string, env events.Envelope) error {
	if p == nil || p.client == nil {
		return fmt.Errorf("kafka producer is nil")
	}
	if strings.TrimSpace(topic) == "" {
		return fmt.Errorf("kafka topic is required")
	}
	raw, err := env.Marshal()
	if err != nil {
		return fmt.Errorf("marshal envelope: %w", err)
	}
	rec := &kgo.Record{
		Topic: topic,
		Key:   []byte(key),
		Value: raw,
	}
	if err := p.client.ProduceSync(ctx, rec).FirstErr(); err != nil {
		return fmt.Errorf("produce to %s: %w", topic, err)
	}
	return nil
}

// Close flushes pending records and closes the producer.
func (p *Producer) Close() {
	if p == nil || p.client == nil {
		return
	}
	_ = p.client.Flush(context.Background())
	p.client.Close()
}

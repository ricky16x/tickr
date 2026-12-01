package kafka

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"tickr/pkg/events"
	"tickr/pkg/logger"
	"tickr/pkg/testutil"
)

func TestKafkaPublishAndConsume(t *testing.T) {
	testutil.RequireIntegration(t)

	brokers := strings.Split(testutil.EnvOrDefault("KAFKA_BROKERS", "localhost:9092"), ",")
	producer, err := NewProducer(ProducerConfig{Brokers: brokers, ClientID: "phase1b-test-producer"})
	if err != nil {
		t.Fatalf("NewProducer failed: %v", err)
	}
	defer producer.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if err := producer.Ping(ctx); err != nil {
		t.Fatalf("kafka ping failed: %v", err)
	}

	corrID := "phase1b-" + uuid.NewString()
	env, err := events.NewEnvelope(
		"system.audit.test",
		"v1",
		"NSE-SIM:RELIANCE",
		corrID,
		"",
		"phase1b-integration-test",
		map[string]any{"probe": corrID},
	)
	if err != nil {
		t.Fatalf("NewEnvelope failed: %v", err)
	}

	receivedCh := make(chan events.Envelope, 1)
	consumer, err := NewConsumer(ConsumerConfig{
		Brokers:         brokers,
		GroupID:         "phase1b-test-group-" + uuid.NewString(),
		ClientID:        "phase1b-test-consumer",
		Topics:          []string{"system.audit.events"},
		Workers:         2,
		StartAtEarliest: true,
	}, logger.New("kafka-test", "info", io.Discard))
	if err != nil {
		t.Fatalf("NewConsumer failed: %v", err)
	}

	consumeCtx, consumeCancel := context.WithCancel(ctx)
	defer consumeCancel()
	errCh := make(chan error, 1)
	go func() {
		errCh <- consumer.Run(consumeCtx, func(_ context.Context, topic, key string, got events.Envelope) error {
			if got.CorrelationID == corrID && key == "NSE-SIM:RELIANCE" && topic == "system.audit.events" {
				select {
				case receivedCh <- got:
				default:
				}
			}
			return nil
		})
	}()

	if err := producer.Publish(ctx, "system.audit.events", "NSE-SIM:RELIANCE", env); err != nil {
		t.Fatalf("Publish failed: %v", err)
	}

	select {
	case got := <-receivedCh:
		if got.EventID != env.EventID {
			t.Fatalf("expected EventID %s, got %s", env.EventID, got.EventID)
		}
		consumeCancel()
	case <-ctx.Done():
		t.Fatal("timed out waiting for published Kafka event")
	}

	if err := <-errCh; err != nil {
		t.Fatalf("consumer Run exited with error: %v", err)
	}
}

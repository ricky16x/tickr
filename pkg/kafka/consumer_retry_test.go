package kafka

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"tickr/pkg/events"
	"tickr/pkg/logger"
	"tickr/pkg/testutil"
)

func TestKafkaRetryHelperAndCancellation(t *testing.T) {
	var attempts atomic.Int32
	err := executeWithRetry(context.Background(), 3, 5*time.Millisecond, func() error {
		if attempts.Add(1) < 3 {
			return errors.New("transient error")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("expected eventual success on 3rd attempt, got %v", err)
	}
	if attempts.Load() != 3 {
		t.Fatalf("expected 3 attempts, got %d", attempts.Load())
	}

	ctx, cancel := context.WithCancel(context.Background())
	var failCount atomic.Int32
	cancel()
	err = executeWithRetry(ctx, 5, 10*time.Millisecond, func() error {
		failCount.Add(1)
		return errors.New("should not continue when cancelled")
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if failCount.Load() != 0 {
		t.Fatalf("expected 0 attempts after cancel, got %d", failCount.Load())
	}
}

func TestKafkaConsumerRetryExhaustionRoutesToDeadLetter(t *testing.T) {
	testutil.RequireIntegration(t)

	brokers := []string{testutil.EnvOrDefault("KAFKA_BROKERS", "localhost:9092")}
	log := logger.New("kafka-dlq-test", "info", io.Discard)

	prod, err := NewProducer(ProducerConfig{Brokers: brokers, ClientID: "kafka-dlq-test"})
	if err != nil {
		t.Fatalf("NewProducer: %v", err)
	}
	defer prod.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	corrID := "dlq-" + uuid.NewString()
	dlqReceived := make(chan events.Envelope, 1)
	dlqConsumer, err := NewConsumer(ConsumerConfig{
		Brokers:  brokers,
		GroupID:  "kafka-dlq-verify-" + uuid.NewString(),
		ClientID: "dlq-verifier",
		Topics:   []string{"system.deadletter.events"},
		Workers:  1,
	}, log)
	if err != nil {
		t.Fatalf("NewConsumer dlq: %v", err)
	}

	var attempts atomic.Int32
	mainConsumer, err := NewConsumer(ConsumerConfig{
		Brokers:            brokers,
		GroupID:            "kafka-main-fail-" + uuid.NewString(),
		ClientID:           "main-fail",
		Topics:             []string{"system.audit.events"},
		Workers:            1,
		MaxRetries:         2,
		RetryBackoff:       10 * time.Millisecond,
		DeadLetterTopic:    "system.deadletter.events",
		DeadLetterProducer: prod,
	}, log)
	if err != nil {
		t.Fatalf("NewConsumer main: %v", err)
	}

	go func() {
		_ = dlqConsumer.Run(ctx, func(_ context.Context, _ string, _ string, env events.Envelope) error {
			if env.CorrelationID == corrID {
				select {
				case dlqReceived <- env:
				default:
				}
			}
			return nil
		})
	}()
	go func() {
		_ = mainConsumer.Run(ctx, func(_ context.Context, _ string, _ string, env events.Envelope) error {
			if env.CorrelationID == corrID {
				attempts.Add(1)
				return errors.New("forced handler failure")
			}
			return nil
		})
	}()

	time.Sleep(1500 * time.Millisecond)

	srcEnv, err := events.NewEnvelope("test.audit", "v1", "agg-1", corrID, "", "test", map[string]string{"probe": corrID})
	if err != nil {
		t.Fatalf("NewEnvelope: %v", err)
	}
	if err := prod.Publish(ctx, "system.audit.events", "agg-1", srcEnv); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	select {
	case dlqEnv := <-dlqReceived:
		if dlqEnv.EventType != "system.deadletter.routed" {
			t.Fatalf("unexpected DLQ event type: %s", dlqEnv.EventType)
		}
		if attempts.Load() != 2 {
			t.Fatalf("expected 2 retry attempts before DLQ, got %d", attempts.Load())
		}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for dead-letter event; attempts=%d", attempts.Load())
	}
}

func TestOffsetTrackerContiguousLowWaterCommit(t *testing.T) {
	tr := newOffsetTracker()
	r0 := &kgo.Record{Topic: "t", Partition: 0, Offset: 0}
	r1 := &kgo.Record{Topic: "t", Partition: 0, Offset: 1}
	r2 := &kgo.Record{Topic: "t", Partition: 0, Offset: 2}
	r3 := &kgo.Record{Topic: "t", Partition: 0, Offset: 3}

	e0 := tr.Register(r0)
	e1 := tr.Register(r1)
	e2 := tr.Register(r2)
	e3 := tr.Register(r3)

	// Completing offsets 2 and 1 out-of-order while offset 0 is in-flight must NOT advance commit mark.
	if got := tr.Complete(e2, true); got != nil {
		t.Fatalf("expected nil commit while offset 0 in-flight, got %d", got.Offset)
	}
	if got := tr.Complete(e1, true); got != nil {
		t.Fatalf("expected nil commit while offset 0 in-flight, got %d", got.Offset)
	}

	// Completing offset 0 cleanly advances contiguous watermark all the way to offset 2!
	got := tr.Complete(e0, true)
	if got == nil || got.Offset != 2 {
		t.Fatalf("expected commit up to offset 2, got %v", got)
	}

	// Marking offset 3 commitOK=false (e.g., interrupted or DLQ failure) blocks commit at offset 2.
	if got := tr.Complete(e3, false); got != nil {
		t.Fatalf("expected nil commit when offset 3 failed, got %d", got.Offset)
	}
}

func TestExecuteWithRetryCapUnboundedUntilSuccess(t *testing.T) {
	var attempts atomic.Int32
	err := executeWithRetryCap(context.Background(), -1, 2*time.Millisecond, 5*time.Millisecond, func() error {
		if attempts.Add(1) < 5 {
			return errors.New("temporary downstream failure")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("expected eventual success, got %v", err)
	}
	if attempts.Load() != 5 {
		t.Fatalf("expected 5 attempts, got %d", attempts.Load())
	}
}

package rabbitmq

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"tickr/pkg/events"
	"tickr/pkg/logger"
	"tickr/pkg/testutil"
)

func TestRabbitMQExecuteWithRetryAndBackoff(t *testing.T) {
	var attempts atomic.Int32
	err := executeWithRetry(context.Background(), 3, 5*time.Millisecond, func() error {
		if attempts.Add(1) < 2 {
			return errors.New("temporary failure")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("expected retry success, got %v", err)
	}
	if attempts.Load() != 2 {
		t.Fatalf("expected 2 attempts, got %d", attempts.Load())
	}
}

func TestRabbitMQRetriesAndDeadLetterRedrive(t *testing.T) {
	testutil.RequireIntegration(t)

	url := testutil.EnvOrDefault("RABBITMQ_URL", "amqp://tickr:tickr_dev_password@localhost:5672/")
	pub, err := NewPublisher(Config{URL: url, ConfirmTimeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("NewPublisher: %v", err)
	}
	defer func() { _ = pub.Close() }()

	log := logger.New("rmq-dlq-test", "info", io.Discard)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	corrID := "rmq-dlq-" + uuid.NewString()
	var failCalls atomic.Int32
	dlqHit := make(chan struct{}, 1)

	pool, err := NewWorkerPool(Config{
		URL:           url,
		Prefetch:      4,
		RetryAttempts: 2,
		RetryBackoff:  10 * time.Millisecond,
		OnDeadLetter: func(_ context.Context, queue string, _ []byte, _ error) {
			if queue == "analytics.backfill" {
				select {
				case dlqHit <- struct{}{}:
				default:
				}
			}
		},
	}, "analytics.backfill", 1, log)
	if err != nil {
		t.Fatalf("NewWorkerPool: %v", err)
	}

	poolCtx, poolCancel := context.WithCancel(ctx)
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- pool.Run(poolCtx, func(_ context.Context, env events.Envelope) error {
			if env.CorrelationID == corrID {
				failCalls.Add(1)
				return errors.New("force dlq")
			}
			return nil
		})
	}()

	env, err := events.NewEnvelope("analytics.backfill.test", "v1", "NSE-SIM:TCS", corrID, "", "rmq-test", map[string]string{"id": corrID})
	if err != nil {
		t.Fatalf("NewEnvelope: %v", err)
	}
	if err := pub.PublishWithOptions(ctx, "tickr.tasks", "analytics.backfill", env, PublishOptions{Expiration: 60 * time.Second}); err != nil {
		t.Fatalf("PublishWithOptions: %v", err)
	}

	select {
	case <-dlqHit:
	case <-ctx.Done():
		poolCancel()
		t.Fatal("timed out waiting for DLQ routing")
	}
	poolCancel()
	if err := <-doneCh; err != nil {
		t.Fatalf("pool Run returned error: %v", err)
	}
	if failCalls.Load() != 2 {
		t.Fatalf("expected 2 retry attempts, got %d", failCalls.Load())
	}

	// Redrive the dead-lettered message back onto analytics.backfill and verify recovery consumption.
	moved, err := RedriveQueue(ctx, Config{URL: url, ConfirmTimeout: 5 * time.Second}, "analytics.backfill.dlq", "tickr.tasks", "analytics.backfill", 25)
	if err != nil {
		t.Fatalf("RedriveQueue: %v", err)
	}
	if moved < 1 {
		t.Fatalf("expected at least 1 redriven message, got %d", moved)
	}

	recoveredCh := make(chan events.Envelope, 1)
	recPool, err := NewWorkerPool(Config{URL: url, Prefetch: 4}, "analytics.backfill", 1, log)
	if err != nil {
		t.Fatalf("NewWorkerPool recovery: %v", err)
	}
	recCtx, recCancel := context.WithCancel(ctx)
	defer recCancel()
	recDone := make(chan error, 1)
	go func() {
		recDone <- recPool.Run(recCtx, func(_ context.Context, got events.Envelope) error {
			if got.CorrelationID == corrID {
				select {
				case recoveredCh <- got:
				default:
				}
			}
			return nil
		})
	}()

	select {
	case got := <-recoveredCh:
		if got.EventID != env.EventID {
			t.Fatalf("expected recovered EventID %s, got %s", env.EventID, got.EventID)
		}
		recCancel()
	case <-ctx.Done():
		recCancel()
		t.Fatal("timed out waiting for redriven DLQ message")
	}
	if err := <-recDone; err != nil {
		t.Fatalf("recovery pool returned error: %v", err)
	}
}

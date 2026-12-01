package rabbitmq

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/google/uuid"
	"tickr/pkg/events"
	"tickr/pkg/logger"
	"tickr/pkg/testutil"
)

func TestRabbitMQPublishAndConsumeWithManualAck(t *testing.T) {
	testutil.RequireIntegration(t)

	url := testutil.EnvOrDefault("RABBITMQ_URL", "amqp://tickr:tickr_dev_password@localhost:5672/")
	pub, err := NewPublisher(Config{URL: url, ConfirmTimeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("NewPublisher failed: %v", err)
	}
	defer func() { _ = pub.Close() }()

	pool, err := NewWorkerPool(Config{URL: url, Prefetch: 4}, "analytics.backfill", 2, logger.New("rmq-test", "info", io.Discard))
	if err != nil {
		t.Fatalf("NewWorkerPool failed: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	corrID := "phase1b-" + uuid.NewString()
	env, err := events.NewEnvelope(
		"analytics.backfill.requested",
		"v1",
		"NSE-SIM:TCS",
		corrID,
		"",
		"phase1b-integration-test",
		map[string]any{"probe": corrID},
	)
	if err != nil {
		t.Fatalf("NewEnvelope failed: %v", err)
	}

	received := make(chan events.Envelope, 1)
	errCh := make(chan error, 1)
	go func() {
		errCh <- pool.Run(ctx, func(_ context.Context, got events.Envelope) error {
			if got.CorrelationID == corrID {
				select {
				case received <- got:
				default:
				}
			}
			return nil
		})
	}()

	if err := pub.Publish(ctx, "tickr.tasks", "analytics.backfill", env); err != nil {
		t.Fatalf("Publish failed: %v", err)
	}

	select {
	case got := <-received:
		if got.EventID != env.EventID {
			t.Fatalf("expected EventID %s, got %s", env.EventID, got.EventID)
		}
		cancel()
	case <-ctx.Done():
		t.Fatal("timed out waiting for RabbitMQ delivery")
	}

	if err := <-errCh; err != nil {
		t.Fatalf("worker pool Run failed: %v", err)
	}
}

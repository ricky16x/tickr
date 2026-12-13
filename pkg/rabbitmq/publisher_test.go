package rabbitmq

import (
	"context"
	"testing"
	"time"

	"tickr/pkg/events"
	"tickr/pkg/testutil"
)

func TestNilPublisherReturnsErrorInsteadOfPanicking(t *testing.T) {
	var p *Publisher
	env, err := events.NewEnvelope("x", "v1", "a", "", "", "test", map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Publish(context.Background(), "ex", "key", env); err == nil {
		t.Fatal("expected error")
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestPublisherAndWorkerReconnectAfterConnectionLoss(t *testing.T) {
	testutil.RequireIntegration(t)
	url := testutil.EnvOrDefault("RABBITMQ_URL", "amqp://tickr:tickr_dev_password@localhost:5672/")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	pub, err := NewPublisher(Config{URL: url})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pub.Close() }()
	const queue = "tickr.test.reconnect"
	if _, err := pub.ch.QueueDeclare(queue, false, false, false, false, nil); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = pub.ch.QueueDelete(queue, false, false, false) }()

	w, err := NewWorkerPool(Config{URL: url}, queue, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 4)
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- w.Run(runCtx, func(_ context.Context, env events.Envelope) error {
			got <- env.AggregateID
			return nil
		})
	}()
	send := func(id string) {
		t.Helper()
		env, _ := events.NewEnvelope("x", "v1", id, "", "", "test", map[string]string{})
		if err := pub.Publish(ctx, "", queue, env); err != nil {
			t.Fatalf("publish %s: %v", id, err)
		}
		select {
		case g := <-got:
			if g != id {
				t.Fatalf("got %s want %s", g, id)
			}
		case <-ctx.Done():
			t.Fatalf("message %s never consumed", id)
		}
	}
	send("before")
	_ = pub.conn.Close()
	_ = w.conn.Close()
	send("after")
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

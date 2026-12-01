package redis

import (
	"context"
	"errors"
	"testing"
	"time"

	"tickr/pkg/testutil"
)

func TestRedisConnectivityAndCaching(t *testing.T) {
	testutil.RequireIntegration(t)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	addr := testutil.EnvOrDefault("REDIS_ADDR", "localhost:6379")
	client, err := NewClient(ctx, Config{Addr: addr})
	if err != nil {
		t.Fatalf("failed to connect redis: %v", err)
	}
	defer func() { _ = client.Close() }()

	if err := client.Ping(ctx); err != nil {
		t.Fatalf("ping failed: %v", err)
	}

	key := "tickr:test:phase1b:quote"
	defer func() { _ = client.Delete(context.Background(), key) }()

	type quoteSample struct {
		Symbol string `json:"symbol"`
		Price  int64  `json:"price"`
	}
	if err := client.SetJSON(ctx, key, quoteSample{Symbol: "AAPL", Price: 19550}, 30*time.Second); err != nil {
		t.Fatalf("SetJSON failed: %v", err)
	}

	var got quoteSample
	if err := client.GetJSON(ctx, key, &got); err != nil {
		t.Fatalf("GetJSON failed: %v", err)
	}
	if got.Symbol != "AAPL" || got.Price != 19550 {
		t.Fatalf("unexpected cached quote: %+v", got)
	}

	var miss quoteSample
	if err := client.GetJSON(ctx, "tickr:test:missing", &miss); !errors.Is(err, ErrCacheMiss) {
		t.Fatalf("expected ErrCacheMiss, got %v", err)
	}

	rlKey := "tickr:test:phase1b:rl"
	defer func() { _ = client.Delete(context.Background(), rlKey) }()
	ok1, err := client.AllowRateLimit(ctx, rlKey, 2, 10*time.Second)
	ok2, _ := client.AllowRateLimit(ctx, rlKey, 2, 10*time.Second)
	ok3, _ := client.AllowRateLimit(ctx, rlKey, 2, 10*time.Second)
	if err != nil || !ok1 || !ok2 || ok3 {
		t.Fatalf("unexpected rate limit sequence: ok1=%v ok2=%v ok3=%v err=%v", ok1, ok2, ok3, err)
	}
}

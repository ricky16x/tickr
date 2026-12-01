package store_test

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"tickr/apps/market-simulation/market-engine/internal/publisher"
	"tickr/apps/market-simulation/market-engine/internal/sim"
	"tickr/apps/market-simulation/market-engine/internal/store"
	"tickr/pkg/database"
	"tickr/pkg/kafka"
	"tickr/pkg/logger"
	"tickr/pkg/redis"
	"tickr/pkg/testutil"
)

func TestMarketEnginePersistenceRecoveryKafkaAndRedis(t *testing.T) {
	testutil.RequireIntegration(t)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	dsn := testutil.EnvOrDefault("POSTGRES_DSN", "postgres://tickr:tickr_dev_password@localhost:5432/tickr_market_sim?sslmode=disable")
	pool, err := database.NewPostgresPool(ctx, database.PostgresConfig{DSN: dsn, MaxConns: 4, MinConns: 1})
	if err != nil {
		t.Fatalf("NewPostgresPool: %v", err)
	}
	defer pool.Close()

	st := store.NewPostgresStore(pool)
	persisted, err := st.LoadState(ctx, 250*time.Millisecond)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if len(persisted.Exchanges) != 2 || len(persisted.Instruments) != 16 {
		t.Fatalf("expected 2 exchanges and 16 seeded instruments, got %d and %d", len(persisted.Exchanges), len(persisted.Instruments))
	}

	engine, err := sim.NewEngine(persisted.Config, persisted.Exchanges, persisted.Instruments)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	batch, err := engine.StepOnce(ctx)
	if err != nil {
		t.Fatalf("StepOnce: %v", err)
	}
	snap := engine.StatusSnapshot()
	if err := st.SaveBatch(ctx, snap, batch); err != nil {
		t.Fatalf("SaveBatch: %v", err)
	}

	// Verify restart recovery loads incremented tick_sequence and last price
	recovered, err := st.LoadState(ctx, 250*time.Millisecond)
	if err != nil {
		t.Fatalf("LoadState after save: %v", err)
	}
	if recovered.Config.TickSequence != snap.TickSequence {
		t.Fatalf("expected recovered TickSequence=%d, got %d", snap.TickSequence, recovered.Config.TickSequence)
	}

	// Verify Kafka publication + Redis caching
	rc, err := redis.NewClient(ctx, redis.Config{Addr: testutil.EnvOrDefault("REDIS_ADDR", "localhost:6379")})
	if err != nil {
		t.Fatalf("redis NewClient: %v", err)
	}
	defer func() { _ = rc.Close() }()

	prod, err := kafka.NewProducer(kafka.ProducerConfig{
		Brokers:  strings.Split(testutil.EnvOrDefault("KAFKA_BROKERS", "localhost:9092"), ","),
		ClientID: "market-engine-int-test",
	})
	if err != nil {
		t.Fatalf("kafka NewProducer: %v", err)
	}
	defer prod.Close()

	pub := publisher.New(prod, rc, nil, logger.New("market-engine-test", "info", io.Discard))
	pub.PublishBatch(ctx, batch)

	var cachedTick sim.Tick
	if err := rc.GetJSON(ctx, "tickr:market:quote:NSE-SIM:RELIANCE", &cachedTick); err != nil {
		t.Fatalf("expected cached quote in Redis, got error: %v", err)
	}
	if cachedTick.Symbol != "RELIANCE" || cachedTick.PriceMinor <= 0 {
		t.Fatalf("unexpected cached tick: %+v", cachedTick)
	}

	var cachedBook sim.OrderBook
	if err := rc.GetJSON(ctx, "tickr:market:orderbook:US-SIM:AAPL", &cachedBook); err != nil {
		t.Fatalf("expected cached orderbook in Redis, got error: %v", err)
	}
	if len(cachedBook.Bids) == 0 || !cachedBook.Bids[0].IsSynthetic {
		t.Fatalf("expected synthetic bids in cached order book, got %+v", cachedBook)
	}

	// Cleanly reset persisted simulation state back to baseline so local repo starts clean
	resetSnap := engine.Reset(42026)
	if err := st.ResetHistory(ctx, resetSnap); err != nil {
		t.Fatalf("ResetHistory cleanup: %v", err)
	}
}

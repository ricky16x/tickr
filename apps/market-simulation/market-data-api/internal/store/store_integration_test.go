package store_test

import (
	"context"
	"testing"
	"time"

	"tickr/apps/market-simulation/market-data-api/internal/aggregator"
	"tickr/apps/market-simulation/market-data-api/internal/service"
	"tickr/apps/market-simulation/market-data-api/internal/store"
	"tickr/pkg/database"
	"tickr/pkg/redis"
	"tickr/pkg/testutil"
)

func TestMarketDataStoreIntegrationAndRedisDegradation(t *testing.T) {
	testutil.RequireIntegration(t)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	dsn := testutil.EnvOrDefault("POSTGRES_DSN", "postgres://tickr:tickr_dev_password@localhost:5432/tickr_market_sim?sslmode=disable")
	pool, err := database.NewPostgresPool(ctx, database.PostgresConfig{DSN: dsn, MaxConns: 4, MinConns: 1})
	if err != nil {
		t.Fatalf("NewPostgresPool: %v", err)
	}
	defer pool.Close()

	rc, err := redis.NewClient(ctx, redis.Config{Addr: testutil.EnvOrDefault("REDIS_ADDR", "localhost:6379")})
	if err != nil {
		t.Fatalf("redis NewClient: %v", err)
	}

	qa := aggregator.NewQuoteAggregator(15 * time.Second)
	bm := aggregator.NewOrderBookManager()
	st := store.NewPostgresRedisStore(pool, rc, qa, bm, store.CacheTTLs{})

	exchanges, err := st.ListExchanges(ctx)
	if err != nil || len(exchanges) != 2 {
		t.Fatalf("expected 2 exchanges, got %d (err=%v)", len(exchanges), err)
	}

	instruments, err := st.ListInstruments(ctx, "NSE-SIM", "ACTIVE")
	if err != nil || len(instruments) != 8 {
		t.Fatalf("expected 8 NSE-SIM instruments, got %d (err=%v)", len(instruments), err)
	}

	// Simulate Redis outage by closing Redis client and verifying graceful fallback to PostgreSQL
	_ = rc.Close()
	degradedStore := store.NewPostgresRedisStore(pool, rc, nil, nil, store.CacheTTLs{})
	q, err := degradedStore.GetQuote(ctx, "US-SIM", "AAPL")
	if err != nil || q.LastPriceMinor <= 0 {
		t.Fatalf("expected graceful Postgres fallback on Redis outage, got %+v err=%v", q, err)
	}
	candles, err := degradedStore.GetCandles(ctx, service.HistoryQuery{ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Interval: "30m", Limit: 10})
	if err != nil {
		t.Fatalf("expected graceful Postgres candle query on Redis outage, got err=%v", err)
	}
	_ = candles
}

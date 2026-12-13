package store

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"tickr/pkg/database"
	"tickr/pkg/testutil"
)

// Concurrent first fills of a not-yet-existing position must all be counted.
func TestConcurrentFirstBuyFillsDoNotLoseShares(t *testing.T) {
	testutil.RequireIntegration(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dsn := testutil.EnvOrDefault("TRADING_POSTGRES_DSN", "postgres://tickr:tickr_dev_password@localhost:5432/tickr_trading?sslmode=disable")
	pool, err := database.NewPostgresPool(ctx, database.PostgresConfig{DSN: dsn, MaxConns: 10, MinConns: 8})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	st := NewPostgresStore(pool)

	id := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, email, display_name, password_hash) VALUES ($1, $1 || '@tickr.dev', 'T', 'h')`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO trading_accounts (id, user_id, currency) VALUES ($1, $1, 'INR')`, id); err != nil {
		t.Fatal(err)
	}

	for round, inst := range []string{"A", "B", "C", "D", "E"} {
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Go(func() {
				if _, err := st.FinalizeBuySettlement(ctx, TradeLeg{
					TradeID: fmt.Sprintf("%s-%d-%d", id, round, i), Side: "BUY", OrderID: "o", UserID: id, AccountID: id,
					InstrumentID: inst, ExchangeID: "NSE-SIM", Symbol: inst, Currency: "INR",
					Quantity: 1, PriceMinor: 100, NotionalMinor: 100,
				}, "s", "t"); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if total, _, err := st.GetAvailableShares(ctx, id, inst); err != nil || total != 8 {
			t.Fatalf("instrument %s: expected 8 shares, got %d err=%v", inst, total, err)
		}
	}
}

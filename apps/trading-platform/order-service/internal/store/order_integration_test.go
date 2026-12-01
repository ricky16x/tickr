package store_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"tickr/apps/trading-platform/order-service/internal/domain"
	"tickr/apps/trading-platform/order-service/internal/store"
	"tickr/pkg/database"
	"tickr/pkg/testutil"
)

func TestPostgresOrderIdempotencyOutboxAndConcurrentSellReservations(t *testing.T) {
	testutil.RequireIntegration(t)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	dsn := testutil.EnvOrDefault("TRADING_POSTGRES_DSN", "postgres://tickr:tickr_dev_password@localhost:5432/tickr_trading?sslmode=disable")
	pool, err := database.NewPostgresPool(ctx, database.PostgresConfig{DSN: dsn, MaxConns: 20, MinConns: 4})
	if err != nil {
		t.Fatalf("NewPostgresPool: %v", err)
	}
	defer pool.Close()

	// Seed an isolated synthetic user, account, and 10-share position for concurrency & lifecycle checks.
	userID := "ord-user-" + uuid.NewString()
	acctID := "ord-acct-" + uuid.NewString()
	instID := "NSE-SIM:RELIANCE"
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, email, display_name, password_hash, status)
		VALUES ($1, $2, 'Order Test User', 'dummy-hash', 'ACTIVE')`,
		userID, userID+"@tickr.dev",
	); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO trading_accounts (id, user_id, currency, status)
		VALUES ($1, $2, 'INR', 'ACTIVE')`,
		acctID, userID,
	); err != nil {
		t.Fatalf("seed account: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO positions (account_id, user_id, instrument_id, exchange_id, symbol, currency, total_quantity, reserved_quantity, avg_cost_minor)
		VALUES ($1, $2, $3, 'NSE-SIM', 'RELIANCE', 'INR', 10, 0, 290000)`,
		acctID, userID, instID,
	); err != nil {
		t.Fatalf("seed position: %v", err)
	}

	st := store.NewPostgresOrderStore(pool)

	// 1. Concurrent idempotency key claim race: 6 goroutines claiming same key -> exactly 1 "NEW"
	idemKey := "conc-idem-" + uuid.NewString()
	var claimed atomic.Int32
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			rec, bErr := st.BeginIdempotency(ctx, userID, idemKey, "hash-abc")
			if bErr == nil && rec.State == "NEW" {
				claimed.Add(1)
			}
		})
	}
	wg.Wait()
	if claimed.Load() != 1 {
		t.Fatalf("expected exactly 1 NEW claim on concurrent idempotency race, got %d", claimed.Load())
	}
	// Mismatched hash must return CONFLICT
	conflict, err := st.BeginIdempotency(ctx, userID, idemKey, "different-hash")
	if err != nil || conflict.State != "CONFLICT" {
		t.Fatalf("expected CONFLICT on changed fingerprint, got %+v err=%v", conflict, err)
	}

	// 2. Concurrent SELL securities reservation race: 10 goroutines trying 3 shares each on 10 shares -> max 3 succeed (9 reserved)
	var secSucc atomic.Int32
	var secWG sync.WaitGroup
	var lastSecResID string
	var resMu sync.Mutex
	for range 10 {
		secWG.Go(func() {
			rid, rErr := st.ReserveSecurities(ctx, uuid.NewString(), acctID, userID, instID, uuid.NewString(), 3)
			if rErr == nil {
				secSucc.Add(1)
				resMu.Lock()
				lastSecResID = rid
				resMu.Unlock()
			}
		})
	}
	secWG.Wait()
	if secSucc.Load() != 3 {
		t.Fatalf("expected exactly 3 SELL reservations out of 10 (3*3=9 <= 10), got %d", secSucc.Load())
	}
	tot, res, err := st.GetAvailableShares(ctx, acctID, instID)
	if err != nil || tot != 10 || res != 9 {
		t.Fatalf("unexpected share counts after race: tot=%d res=%d err=%v", tot, res, err)
	}
	if err := st.ReleaseSecurities(ctx, lastSecResID, 3, false); err != nil {
		t.Fatalf("ReleaseSecurities: %v", err)
	}
	tot2, res2, _ := st.GetAvailableShares(ctx, acctID, instID)
	if tot2 != 10 || res2 != 6 {
		t.Fatalf("expected reserved=6 after releasing 3 shares, got tot=%d res=%d", tot2, res2)
	}

	// 3. Order + Outbox transactional persistence & lifecycle state transitions
	limPx := int64(295000)
	ord := domain.Order{
		ID:                  uuid.NewString(),
		UserID:              userID,
		AccountID:           acctID,
		ExchangeID:          "NSE-SIM",
		Symbol:              "RELIANCE",
		InstrumentID:        instID,
		Side:                domain.SideBuy,
		OrderType:           domain.OrderTypeLimit,
		TimeInForce:         domain.TIFDay,
		Currency:            "INR",
		Quantity:            10,
		FilledQuantity:      0,
		RemainingQuantity:   10,
		LimitPriceMinor:     &limPx,
		Status:              domain.StatusAccepted,
		ReservationID:       "res-" + uuid.NewString(),
		ReservedAmountMinor: 2950000,
		IdempotencyKey:      idemKey,
		CorrelationID:       "corr-test",
		CreatedAt:           time.Now().UTC(),
		UpdatedAt:           time.Now().UTC(),
	}
	if err := st.CreateAcceptedOrderWithOutbox(ctx, ord); err != nil {
		t.Fatalf("CreateAcceptedOrderWithOutbox: %v", err)
	}
	if _, err := st.ApplyMatchingOutcome(ctx, ord.ID, domain.StatusPartiallyFilled, 4, 6, 294500, 4*294500, "", "matching-engine"); err != nil {
		t.Fatalf("ApplyMatchingOutcome partial: %v", err)
	}
	if _, err := st.ApplyMatchingOutcome(ctx, ord.ID, domain.StatusFilled, 10, 0, 294800, 6*295000, "", "matching-engine"); err != nil {
		t.Fatalf("ApplyMatchingOutcome filled: %v", err)
	}
	fetched, evs, err := st.GetOrder(ctx, userID, ord.ID)
	if err != nil || fetched.Status != domain.StatusFilled || fetched.FilledQuantity != 10 || len(evs) != 3 {
		t.Fatalf("unexpected fetched order/events: ord=%+v evs=%d err=%v", fetched, len(evs), err)
	}
	// Attempting invalid post-FILLED cancellation must be ignored or preserve FILLED without reverting state
	afterCancel, err := st.ApplyMatchingOutcome(ctx, ord.ID, domain.StatusCancelled, 10, 0, 294800, 0, "late cancel", "user")
	if err != nil || afterCancel.Status != domain.StatusFilled {
		t.Fatalf("post-FILLED order mutated improperly: %+v err=%v", afterCancel, err)
	}

	var outboxCnt int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM order_outbox WHERE aggregate_id = $1`, ord.ID).Scan(&outboxCnt); err != nil || outboxCnt != 3 {
		t.Fatalf("expected 3 transactional order_outbox records, got %d err=%v", outboxCnt, err)
	}
}

package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"tickr/apps/trading-platform/order-service/internal/domain"
	"tickr/apps/trading-platform/order-service/internal/store"
	"tickr/pkg/database"
	"tickr/pkg/testutil"
)

// A retried submission keeps its order ID but holds a new reservation, which must be releasable too.
func TestReleaseTaskIsRequeuedForNewReservation(t *testing.T) {
	testutil.RequireIntegration(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	dsn := testutil.EnvOrDefault("TRADING_POSTGRES_DSN", "postgres://tickr:tickr_dev_password@localhost:5432/tickr_trading?sslmode=disable")
	pool, err := database.NewPostgresPool(ctx, database.PostgresConfig{DSN: dsn, MaxConns: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	st := store.NewPostgresOrderStore(pool)

	orderID := uuid.NewString()
	enqueue := func(reservation string) bool {
		t.Helper()
		done, err := st.EnqueueReleaseTask(ctx, domain.ReleaseTask{
			OrderID: orderID, UserID: "u", AccountID: "a", Side: "BUY", Currency: "INR",
			ReservationID: reservation, ReleaseAmountMinor: 100, IdempotencyKey: "k:" + reservation,
		})
		if err != nil {
			t.Fatal(err)
		}
		return done
	}
	if enqueue("res-1") {
		t.Fatal("first release reported as done")
	}
	if err := st.CompleteReleaseTask(ctx, orderID); err != nil {
		t.Fatal(err)
	}
	if !enqueue("res-1") {
		t.Fatal("same reservation must not be released twice")
	}
	if enqueue("res-2") {
		t.Fatal("new reservation was skipped and would leak")
	}
}

package store_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"tickr/apps/trading-platform/ledger-service/internal/store"
	"tickr/pkg/database"
	"tickr/pkg/money"
	"tickr/pkg/testutil"
)

func TestLedgerDoubleEntryImmutabilityPartialSettlementAndConcurrency(t *testing.T) {
	testutil.RequireIntegration(t)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	dsn := testutil.EnvOrDefault("LEDGER_POSTGRES_DSN", "postgres://tickr:tickr_dev_password@localhost:5432/tickr_ledger?sslmode=disable")
	pool, err := database.NewPostgresPool(ctx, database.PostgresConfig{DSN: dsn, MaxConns: 24, MinConns: 4})
	if err != nil {
		t.Fatalf("NewPostgresPool: %v", err)
	}
	defer pool.Close()

	st := store.NewPostgresLedgerStore(pool)
	userID := "test-user-" + uuid.NewString()
	acctID := "test-acct-" + uuid.NewString()

	// 1. Create INR account with initial funding of INR 1000.00 (100000 paise) + test idempotency
	initKey := "init-" + acctID
	bal1, err := st.CreateAccount(ctx, initKey, userID, acctID, money.INR, 100000, "corr-1")
	if err != nil || bal1.AvailableMinor != 100000 || bal1.TotalMinor != 100000 {
		t.Fatalf("CreateAccount failed: %+v err=%v", bal1, err)
	}
	// Duplicate call with same idempotency key must NOT double-fund
	balDup, err := st.CreateAccount(ctx, initKey, userID, acctID, money.INR, 100000, "corr-1")
	if err != nil || balDup.AvailableMinor != 100000 {
		t.Fatalf("expected idempotent initial funding=100000, got %+v err=%v", balDup, err)
	}

	// 2. Verify user isolation (another user cannot query this account)
	if _, err := st.GetBalance(ctx, acctID, "other-user", money.INR); err == nil {
		t.Fatal("expected error when non-owner requests balance")
	}

	// 3. Verify posted ledger_entries immutability trigger
	_, err = pool.Exec(ctx, `UPDATE ledger_entries SET amount_minor = 1 WHERE ledger_account_id = $1`, "USER:"+acctID+":AVAILABLE")
	if err == nil {
		t.Fatal("expected immutability trigger to reject UPDATE on ledger_entries")
	}

	// 4. Reserve 40000, partial settle 15000, partial release 10000, expire remaining 15000
	resAmt, _ := money.New(40000, money.INR)
	res, err := st.ReserveFunds(ctx, "res-1-"+acctID, acctID, userID, "instr-1", resAmt, nil, "corr-2")
	if err != nil || res.RemainingAmountMinor != 40000 {
		t.Fatalf("ReserveFunds failed: %+v err=%v", res, err)
	}

	settleAmt, _ := money.New(15000, money.INR)
	settle, err := st.SettleTrade(ctx, "settle-1-"+acctID, res.ID, "fill-1", settleAmt, "corr-3")
	if err != nil || settle.RemainingReservedMinor != 25000 {
		t.Fatalf("SettleTrade failed: %+v err=%v", settle, err)
	}

	// Duplicate settlement idempotency check
	settleDup, err := st.SettleTrade(ctx, "settle-1-"+acctID, res.ID, "fill-1", settleAmt, "corr-3")
	if err != nil || settleDup.SettlementID != settle.SettlementID {
		t.Fatalf("expected idempotent settlement return, got %+v err=%v", settleDup, err)
	}

	rel, err := st.ReleaseFunds(ctx, "rel-1-"+acctID, res.ID, 10000, false, "corr-4")
	if err != nil || rel.RemainingAmountMinor != 15000 || rel.Status != "PARTIALLY_SETTLED" {
		t.Fatalf("partial release failed: %+v err=%v", rel, err)
	}

	exp, err := st.ReleaseFunds(ctx, "exp-1-"+acctID, res.ID, 0, true, "corr-5")
	if err != nil || exp.RemainingAmountMinor != 0 || exp.Status != "EXPIRED" {
		t.Fatalf("expire reservation failed: %+v err=%v", exp, err)
	}

	// Compensation reversal of the settlement transaction refunds 15000 back to available balance.
	if _, err := st.PostCompensation(ctx, "comp-1-"+acctID, settle.LedgerTransactionID, "reconciler", "corr-6", "test reversal"); err != nil {
		t.Fatalf("PostCompensation failed: %v", err)
	}
	balAfterComp, err := st.GetBalance(ctx, acctID, userID, money.INR)
	if err != nil || balAfterComp.AvailableMinor != 100000 || balAfterComp.ReservedMinor != 0 || balAfterComp.TotalMinor != 100000 {
		t.Fatalf("expected restored 100000 available after compensation, got %+v err=%v", balAfterComp, err)
	}

	// 5. Concurrent reservation stress test on a fresh USD account (10000 cents = $100.00; 20 goroutines trying 1500 cents each -> max 6 succeed = 9000 cents)
	usdAcct := "usd-acct-" + uuid.NewString()
	if _, err := st.CreateAccount(ctx, "init-"+usdAcct, userID, usdAcct, money.USD, 10000, "corr-usd"); err != nil {
		t.Fatalf("CreateAccount USD: %v", err)
	}

	var succeeded atomic.Int32
	var wg sync.WaitGroup
	reqAmt, _ := money.New(1500, money.USD)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, rErr := st.ReserveFunds(ctx, uuid.NewString(), usdAcct, userID, "conc", reqAmt, nil, "corr-conc")
			if rErr == nil {
				succeeded.Add(1)
			}
		}(i)
	}
	wg.Wait()

	if succeeded.Load() != 6 {
		t.Fatalf("expected exactly 6 concurrent reservations out of 20 (6*1500=9000 <= 10000), got %d", succeeded.Load())
	}

	usdBal, err := st.GetBalance(ctx, usdAcct, userID, money.USD)
	if err != nil {
		t.Fatalf("GetBalance USD: %v", err)
	}
	if usdBal.AvailableMinor != 1000 || usdBal.ReservedMinor != 9000 || usdBal.TotalMinor != 10000 {
		t.Fatalf("overspending or balance corruption detected: %+v", usdBal)
	}

	// 6. Full reconciliation check must report CLEAN with 0 discrepancies
	rep, err := st.Reconcile(ctx)
	if err != nil {
		t.Fatalf("Reconcile failed: %v", err)
	}
	if rep.Status != "CLEAN" || rep.DiscrepancyCount != 0 {
		t.Fatalf("expected CLEAN reconciliation, got %+v", rep)
	}
}

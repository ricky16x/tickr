package store

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"tickr/apps/trading-platform/portfolio-service/internal/domain"
	"tickr/pkg/database"
	"tickr/pkg/testutil"
)

func TestPostgresPortfolioPartialFillsSettlementRecoveryAndReconciliation(t *testing.T) {
	testutil.RequireIntegration(t)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	dsn := testutil.EnvOrDefault("TRADING_POSTGRES_DSN", "postgres://tickr:tickr_dev_password@localhost:5432/tickr_trading?sslmode=disable")
	pool, err := database.NewPostgresPool(ctx, database.PostgresConfig{DSN: dsn, MaxConns: 5})
	if err != nil {
		t.Fatalf("NewPostgresPool: %v", err)
	}
	defer pool.Close()

	st := NewPostgresStore(pool)
	runID := uuid.NewString()
	buyerID := "p-buy-" + runID
	sellerID := "p-sell-" + runID
	buyerAcct := "pa-buy-" + runID
	sellerAcct := "pa-sell-" + runID
	secResID := "sec-res-" + runID

	for _, u := range []struct{ uid, aid, email string }{
		{buyerID, buyerAcct, buyerID + "@tickr.dev"},
		{sellerID, sellerAcct, sellerID + "@tickr.dev"},
	} {
		if _, err := pool.Exec(ctx, `INSERT INTO users (id, email, display_name, password_hash, status) VALUES ($1, $2, 'Trader', 'hash', 'ACTIVE')`, u.uid, u.email); err != nil {
			t.Fatalf("seed user %s: %v", u.uid, err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO trading_accounts (id, user_id, currency, status) VALUES ($1, $2, 'INR', 'ACTIVE')`, u.aid, u.uid); err != nil {
			t.Fatalf("seed trading_account %s: %v", u.aid, err)
		}
	}

	// Seed seller with 10 shares of NSE-SIM:TCS and an active 8-share SELL reservation
	if _, err := pool.Exec(ctx, `
		INSERT INTO positions (account_id, user_id, instrument_id, exchange_id, symbol, currency, total_quantity, reserved_quantity, avg_cost_minor, total_cost_minor, realized_pnl_minor)
		VALUES ($1, $2, 'NSE-SIM:TCS', 'NSE-SIM', 'TCS', 'INR', 10, 8, 400000, 4000000, 0)`,
		sellerAcct, sellerID,
	); err != nil {
		t.Fatalf("seed seller position: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO security_reservations (id, idempotency_key, account_id, user_id, instrument_id, reference_id, original_quantity, remaining_quantity, settled_quantity, status)
		VALUES ($1, $2, $3, $4, 'NSE-SIM:TCS', 'ord-sell-1', 8, 8, 0, 'ACTIVE')`,
		secResID, "idem-"+secResID, sellerAcct, sellerID,
	); err != nil {
		t.Fatalf("seed security_reservation: %v", err)
	}

	trade1 := "tr-1-" + runID
	trade2 := "tr-2-" + runID
	buyLeg1 := TradeLeg{
		TradeID: trade1, Side: "BUY", OrderID: "ord-buy-1", UserID: buyerID, AccountID: buyerAcct,
		InstrumentID: "NSE-SIM:TCS", ExchangeID: "NSE-SIM", Symbol: "TCS", Currency: "INR",
		ReservationID: "fund-res-1", Quantity: 4, PriceMinor: 410000, NotionalMinor: 1640000,
		EventID: "ev-buy-1-" + runID, ExecutedAt: time.Now().UTC(),
	}
	buyLeg2 := TradeLeg{
		TradeID: trade2, Side: "BUY", OrderID: "ord-buy-1", UserID: buyerID, AccountID: buyerAcct,
		InstrumentID: "NSE-SIM:TCS", ExchangeID: "NSE-SIM", Symbol: "TCS", Currency: "INR",
		ReservationID: "fund-res-1", Quantity: 6, PriceMinor: 420000, NotionalMinor: 2520000,
		EventID: "ev-buy-2-" + runID, ExecutedAt: time.Now().UTC(),
	}

	if _, err := st.FinalizeBuySettlement(ctx, buyLeg1, "ls-1", "lt-1"); err != nil {
		t.Fatalf("FinalizeBuySettlement 1: %v", err)
	}
	// Duplicate call must be a no-op keeping avg_cost = 410000, qty = 4
	if posDup, err := st.FinalizeBuySettlement(ctx, buyLeg1, "ls-1", "lt-1"); err != nil || posDup.TotalQuantity != 4 {
		t.Fatalf("duplicate buy settlement corrupted state: %+v err=%v", posDup, err)
	}
	posBuy, err := st.FinalizeBuySettlement(ctx, buyLeg2, "ls-2", "lt-2")
	if err != nil {
		t.Fatalf("FinalizeBuySettlement 2: %v", err)
	}
	if posBuy.TotalQuantity != 10 || posBuy.TotalCostMinor != 4160000 || posBuy.AvgCostMinor != 416000 {
		t.Fatalf("unexpected weighted buy position: %+v", posBuy)
	}

	// Seller fills 3 of 8 reserved @ 420000 (cost 400000/sh -> realized profit = +60000)
	sellLeg1 := TradeLeg{
		TradeID: trade1, Side: "SELL", OrderID: "ord-sell-1", UserID: sellerID, AccountID: sellerAcct,
		InstrumentID: "NSE-SIM:TCS", ExchangeID: "NSE-SIM", Symbol: "TCS", Currency: "INR",
		ReservationID: secResID, Quantity: 3, PriceMinor: 420000, NotionalMinor: 1260000,
		EventID: "ev-sell-1-" + runID, ExecutedAt: time.Now().UTC(),
	}
	posSell, delta, err := st.FinalizeSellSettlement(ctx, sellLeg1, "cs-1", "ct-1")
	if err != nil {
		t.Fatalf("FinalizeSellSettlement: %v", err)
	}
	if delta != 60000 || posSell.TotalQuantity != 7 || posSell.ReservedQuantity != 5 || posSell.RealizedPnLMinor != 60000 {
		t.Fatalf("unexpected sell settlement outcome: pos=%+v delta=%d", posSell, delta)
	}

	// Save snapshot and verify retrieval
	if _, err := st.SaveSnapshot(ctx, domain.AccountSummary{
		AccountID: buyerAcct, UserID: buyerID, Currency: "INR",
		CashAvailableMinor: 1000000, CashTotalMinor: 1000000, HoldingsMarketMinor: 4200000, TotalEquityMinor: 5200000,
	}, nil); err != nil {
		t.Fatalf("SaveSnapshot: %v", err)
	}
	snaps, err := st.ListSnapshots(ctx, buyerID, "INR", 10)
	if err != nil || len(snaps) != 1 || snaps[0].TotalEquityMinor != 5200000 {
		t.Fatalf("ListSnapshots mismatch: %+v err=%v", snaps, err)
	}

	// Insert an unsettled trade row directly in trades and verify ListUnsettledTrades + CheckConsistency detect it!
	unsettledID := "tr-unsettled-" + runID
	uniqSeq := time.Now().UnixNano()
	if _, err := pool.Exec(ctx, `
		INSERT INTO trades (
			trade_id, instrument_id, exchange_id, symbol, currency, match_sequence,
			price_minor, quantity, buy_order_id, sell_order_id,
			buyer_user_id, seller_user_id, buyer_account_id, seller_account_id,
			buy_reservation_id, sell_reservation_id, aggressor_side, counterparty_type, liquidity_role
		)
		VALUES ($1, 'NSE-SIM:TCS', 'NSE-SIM', 'TCS', 'INR', $2, 420000, 2, 'ord-buy-u', 'syn', $3, '', $4, '', 'res-u', '', 'BUY', 'SYNTHETIC', 'SYNTHETIC_ASK')`,
		unsettledID, uniqSeq, buyerID, buyerAcct,
	); err != nil {
		t.Fatalf("insert unsettled trade: %v", err)
	}

	unsettled, err := st.ListUnsettledTrades(ctx, buyerID, 10)
	if err != nil || len(unsettled) != 1 || unsettled[0].TradeID != unsettledID {
		t.Fatalf("expected 1 unsettled trade %s, got %+v err=%v", unsettledID, unsettled, err)
	}
	rep, err := st.CheckConsistency(ctx, buyerID, 0)
	if err != nil || rep.Status != "DISCREPANCY_FOUND" || rep.DiscrepancyCount < 1 {
		t.Fatalf("expected DISCREPANCY_FOUND for unsettled trade, got %+v err=%v", rep, err)
	}
	// Mark settled and verify CLEAN
	if _, err := st.FinalizeBuySettlement(ctx, TradeLeg{
		TradeID: unsettledID, Side: "BUY", OrderID: "ord-buy-u", UserID: buyerID, AccountID: buyerAcct,
		InstrumentID: "NSE-SIM:TCS", ExchangeID: "NSE-SIM", Symbol: "TCS", Currency: "INR",
		Quantity: 2, PriceMinor: 420000, NotionalMinor: 840000,
	}, "ls-u", "lt-u"); err != nil {
		t.Fatalf("finalize unsettled trade: %v", err)
	}
	repClean, err := st.CheckConsistency(ctx, sellerID, 0)
	if err != nil || repClean.Status != "CLEAN" || repClean.DiscrepancyCount != 0 {
		t.Fatalf("expected CLEAN seller reconciliation, got %+v err=%v", repClean, err)
	}

	var outboxCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM portfolio_outbox WHERE partition_key = $1 AND topic = 'trading.positions.updated'`, buyerID).Scan(&outboxCount); err != nil || outboxCount < 3 {
		t.Fatalf("expected portfolio_outbox rows for buyer, got %d err=%v", outboxCount, err)
	}

	// Verify portfolio-service ReserveSecurities / ReleaseSecurities ownership & conservation
	if err := st.ReleaseSecurities(ctx, secResID, 2, false); err != nil {
		t.Fatalf("ReleaseSecurities: %v", err)
	}
	totShares, resShares, err := st.GetAvailableShares(ctx, sellerAcct, "NSE-SIM:TCS")
	if err != nil || totShares != 7 || resShares != 3 {
		t.Fatalf("expected total=7 reserved=3 after partial release, got tot=%d res=%d err=%v", totShares, resShares, err)
	}
	extraRes, err := st.ReserveSecurities(ctx, "sec-res-extra-"+runID, sellerAcct, sellerID, "NSE-SIM:TCS", "ord-sell-2", 4)
	if err != nil || extraRes == "" {
		t.Fatalf("ReserveSecurities 4 unencumbered shares failed: res=%q err=%v", extraRes, err)
	}
}

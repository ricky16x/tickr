package persistence_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"tickr/apps/trading-platform/matching-engine/internal/actors"
	"tickr/apps/trading-platform/matching-engine/internal/matching"
	"tickr/apps/trading-platform/matching-engine/internal/orderbook"
	"tickr/apps/trading-platform/matching-engine/internal/persistence"
	"tickr/apps/trading-platform/matching-engine/internal/recovery"
	"tickr/pkg/database"
	"tickr/pkg/testutil"
)

func TestPostgresPersistenceSnapshotsAndDeterministicRecovery(t *testing.T) {
	testutil.RequireIntegration(t)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	dsn := testutil.EnvOrDefault("TRADING_POSTGRES_DSN", "postgres://tickr:tickr_dev_password@localhost:5432/tickr_trading?sslmode=disable")
	pool, err := database.NewPostgresPool(ctx, database.PostgresConfig{DSN: dsn, MaxConns: 12, MinConns: 2})
	if err != nil {
		t.Fatalf("NewPostgresPool: %v", err)
	}
	defer pool.Close()

	st := persistence.NewPostgresStore(pool)
	instID := "NSE-SIM:REC_" + uuid.NewString()[:8]
	now := time.Now().UTC()

	// Snapshot every 2 commands so command 2 creates snapshot, command 3 replays after snapshot!
	mgr := actors.NewManager(ctx, actors.Config{
		QueueSize:        32,
		SnapshotInterval: 2,
		Persister:        st,
	})

	// 1. Resting buy @ 10000 qty=10 (seq 1)
	r1, err := mgr.Dispatch(ctx, matching.Command{
		CommandID: "rec-cmd-1-" + instID, Type: matching.CmdSubmit, InstrumentID: instID,
		ExchangeID: "NSE-SIM", Symbol: "TEST", Currency: "INR",
		OrderID: "rec-buy-1-" + instID, UserID: "u1", AccountID: "a1",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 10, PriceMinor: 10000, Now: now,
	})
	if err != nil || r1.OrderStatus != matching.StatusOpen {
		t.Fatalf("cmd 1 failed: %+v err=%v", r1, err)
	}

	// 2. Crossing sell @ 9950 qty=4 -> partial fill on buy-1 (seq 2 -> triggers snapshot!)
	r2, err := mgr.Dispatch(ctx, matching.Command{
		CommandID: "rec-cmd-2-" + instID, Type: matching.CmdSubmit, InstrumentID: instID,
		ExchangeID: "NSE-SIM", Symbol: "TEST", Currency: "INR",
		OrderID: "rec-sell-1-" + instID, UserID: "u2", AccountID: "a2",
		Side: orderbook.SideSell, OrderType: orderbook.OrderTypeLimit, Quantity: 4, PriceMinor: 9950, Now: now,
	})
	if err != nil || len(r2.Trades) != 1 || r2.Trades[0].PriceMinor != 10000 || r2.Trades[0].Quantity != 4 {
		t.Fatalf("cmd 2 failed: %+v err=%v", r2, err)
	}

	// 3. Another resting buy @ 10100 qty=7 after snapshot (seq 3 -> must be replayed after snapshot)
	r3, err := mgr.Dispatch(ctx, matching.Command{
		CommandID: "rec-cmd-3-" + instID, Type: matching.CmdSubmit, InstrumentID: instID,
		ExchangeID: "NSE-SIM", Symbol: "TEST", Currency: "INR",
		OrderID: "rec-buy-2-" + instID, UserID: "u3", AccountID: "a3",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 7, PriceMinor: 10100, Now: now,
	})
	if err != nil || r3.OrderStatus != matching.StatusOpen {
		t.Fatalf("cmd 3 failed: %+v err=%v", r3, err)
	}

	origDepth, origSeq, ok := mgr.Depth(ctx, instID, 5)
	if !ok || origSeq != 3 || len(origDepth.Bids) != 2 {
		t.Fatalf("unexpected pre-recovery depth: ok=%v seq=%d depth=%+v", ok, origSeq, origDepth)
	}
	mgr.Close()

	// Recover from snapshot(seq=2) + replay(seq=3)
	recEng, err := recovery.RecoverInstrument(ctx, pool, instID)
	if err != nil {
		t.Fatalf("RecoverInstrument failed: %v", err)
	}
	if recEng.LastSequence() != 3 {
		t.Fatalf("expected recovered seq=3, got %d", recEng.LastSequence())
	}
	recDepth := recEng.Depth(5)
	if len(recDepth.Bids) != 2 || recDepth.Bids[0].PriceMinor != 10100 || recDepth.Bids[0].TotalQuantity != 7 ||
		recDepth.Bids[1].PriceMinor != 10000 || recDepth.Bids[1].TotalQuantity != 6 {
		t.Fatalf("recovered book mismatch: %+v (want 7@10100, 6@10000)", recDepth)
	}

	// Re-submitting command_id from before crash must be detected as duplicate without side effects!
	dupRes := recEng.ApplyCommand(matching.Command{
		CommandID: "rec-cmd-1-" + instID, Type: matching.CmdSubmit, InstrumentID: instID,
		ExchangeID: "NSE-SIM", Symbol: "TEST", Currency: "INR",
		OrderID: "rec-buy-1-" + instID, UserID: "u1", AccountID: "a1",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 10, PriceMinor: 10000, Now: now,
	})
	if !dupRes.Duplicate {
		t.Fatal("expected post-recovery duplicate detection on rec-cmd-1")
	}

	// Verify durable trade & outbox rows exist in PostgreSQL
	var tradeCnt, outboxCnt int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM trades WHERE instrument_id = $1`, instID).Scan(&tradeCnt); err != nil || tradeCnt != 1 {
		t.Fatalf("expected 1 persisted trade, got %d err=%v", tradeCnt, err)
	}
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM matching_outbox WHERE partition_key = $1`, instID).Scan(&outboxCnt); err != nil || outboxCnt < 3 {
		t.Fatalf("expected matching_outbox events >= 3, got %d err=%v", outboxCnt, err)
	}
}

package matching_test

import (
	"fmt"
	"testing"
	"time"

	"tickr/apps/trading-platform/matching-engine/internal/matching"
	"tickr/apps/trading-platform/matching-engine/internal/orderbook"
)

func newTestEngine() *matching.InstrumentEngine {
	return matching.NewInstrumentEngine("NSE-SIM:RELIANCE", "NSE-SIM", "RELIANCE", "INR")
}

func assertInvariants(t *testing.T, eng *matching.InstrumentEngine, updates ...matching.OrderUpdate) {
	t.Helper()
	if err := eng.Book().VerifyInvariants(); err != nil {
		t.Fatalf("book invariant violated: %v", err)
	}
	for _, u := range updates {
		if u.FilledQuantity < 0 || u.RemainingQuantity < 0 {
			t.Fatalf("negative quantity in update: %+v", u)
		}
	}
}

func TestPriceTimePriorityFIFOAndPartialFills(t *testing.T) {
	eng := newTestEngine()
	now := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)

	// Two resting SELL limits at 295000 (FIFO check) and one at 294500 (better price priority)
	r1 := eng.ApplyCommand(matching.Command{
		CommandID: "c1", Type: matching.CmdSubmit, OrderID: "sell-1", UserID: "u1", AccountID: "a1",
		Side: orderbook.SideSell, OrderType: orderbook.OrderTypeLimit, Quantity: 5, PriceMinor: 295000, Now: now,
	})
	r2 := eng.ApplyCommand(matching.Command{
		CommandID: "c2", Type: matching.CmdSubmit, OrderID: "sell-2", UserID: "u2", AccountID: "a2",
		Side: orderbook.SideSell, OrderType: orderbook.OrderTypeLimit, Quantity: 5, PriceMinor: 295000, Now: now,
	})
	r3 := eng.ApplyCommand(matching.Command{
		CommandID: "c3", Type: matching.CmdSubmit, OrderID: "sell-best", UserID: "u3", AccountID: "a3",
		Side: orderbook.SideSell, OrderType: orderbook.OrderTypeLimit, Quantity: 4, PriceMinor: 294500, Now: now,
	})
	if r1.OrderStatus != matching.StatusOpen || r2.OrderStatus != matching.StatusOpen || r3.OrderStatus != matching.StatusOpen {
		t.Fatalf("expected resting sells OPEN")
	}

	// Buy LIMIT 11 @ 295500 -> must execute 4 @ 294500 (sell-best), 5 @ 295000 (sell-1), 2 @ 295000 (sell-2)
	buyRes := eng.ApplyCommand(matching.Command{
		CommandID: "c4", Type: matching.CmdSubmit, OrderID: "buy-1", UserID: "buyer", AccountID: "ab",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 11, PriceMinor: 295500, Now: now,
	})
	if buyRes.OrderStatus != matching.StatusFilled || buyRes.FilledQuantity != 11 || buyRes.RemainingQuantity != 0 {
		t.Fatalf("expected buy FILLED=11, got %+v", buyRes)
	}
	if len(buyRes.Trades) != 3 {
		t.Fatalf("expected 3 trades, got %d", len(buyRes.Trades))
	}
	if buyRes.Trades[0].SellOrderID != "sell-best" || buyRes.Trades[0].PriceMinor != 294500 || buyRes.Trades[0].Quantity != 4 {
		t.Fatalf("trade 0 violated price priority: %+v", buyRes.Trades[0])
	}
	if buyRes.Trades[1].SellOrderID != "sell-1" || buyRes.Trades[1].PriceMinor != 295000 || buyRes.Trades[1].Quantity != 5 {
		t.Fatalf("trade 1 violated FIFO priority: %+v", buyRes.Trades[1])
	}
	if buyRes.Trades[2].SellOrderID != "sell-2" || buyRes.Trades[2].PriceMinor != 295000 || buyRes.Trades[2].Quantity != 2 {
		t.Fatalf("trade 2 partial fill mismatch: %+v", buyRes.Trades[2])
	}

	// Verify limit order price protection: buy LIMIT 294000 does not cross remaining sell-2 @ 295000
	nonCross := eng.ApplyCommand(matching.Command{
		CommandID: "c5", Type: matching.CmdSubmit, OrderID: "buy-low", UserID: "buyer", AccountID: "ab",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 2, PriceMinor: 294000, Now: now,
	})
	if len(nonCross.Trades) != 0 || nonCross.OrderStatus != matching.StatusOpen {
		t.Fatalf("limit order crossed worse price: %+v", nonCross)
	}
	assertInvariants(t, eng, buyRes.OrderUpdates...)
}

func TestMarketOrdersInsufficientLiquidityAndSyntheticPriority(t *testing.T) {
	eng := newTestEngine()
	now := time.Now().UTC()

	// Seed synthetic book ask: 5 @ 295000
	eng.ApplyCommand(matching.Command{
		CommandID: "syn1", Type: matching.CmdSyntheticBook, Now: now,
		SynBids: []orderbook.SyntheticLevel{{PriceMinor: 294000, Quantity: 10}},
		SynAsks: []orderbook.SyntheticLevel{{PriceMinor: 295000, Quantity: 5}},
	})
	// Place real user ask at same 295000 -> user ask must match BEFORE synthetic ask
	eng.ApplyCommand(matching.Command{
		CommandID: "u-ask", Type: matching.CmdSubmit, OrderID: "user-ask-1", UserID: "seller1", AccountID: "as1",
		Side: orderbook.SideSell, OrderType: orderbook.OrderTypeLimit, Quantity: 3, PriceMinor: 295000, Now: now,
	})

	// Buy MARKET for 10 -> fills 3 (USER_TO_USER), 5 (SYNTHETIC), cancels remaining 2 (insufficient liquidity)
	mktRes := eng.ApplyCommand(matching.Command{
		CommandID: "mkt-buy", Type: matching.CmdSubmit, OrderID: "buy-mkt-1", UserID: "buyer1", AccountID: "ab1",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeMarket, Quantity: 10, Now: now,
	})
	if mktRes.OrderStatus != matching.StatusCancelled || mktRes.FilledQuantity != 8 || mktRes.RemainingQuantity != 2 {
		t.Fatalf("expected CANCELLED with filled=8 remaining=2, got %+v", mktRes)
	}
	if len(mktRes.Trades) != 2 ||
		mktRes.Trades[0].CounterpartyType != matching.CounterpartyUserToUser ||
		mktRes.Trades[1].CounterpartyType != matching.CounterpartySynthetic ||
		mktRes.Trades[1].LiquidityRole != matching.LiquiditySyntheticAsk {
		t.Fatalf("unexpected trade priority/classification: %+v", mktRes.Trades)
	}
	// Synthetic execution must never invent fake buyer/seller IDs
	if mktRes.Trades[1].SellerUserID != "" || mktRes.Trades[1].SellerAccountID != "" {
		t.Fatalf("synthetic trade invented seller account/user: %+v", mktRes.Trades[1])
	}
	assertInvariants(t, eng, mktRes.OrderUpdates...)
}

func TestStopOrdersCancelModifyExpireDuplicateAndSnapshotRecovery(t *testing.T) {
	eng := newTestEngine()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	// Add synthetic ask @ 300000
	eng.ApplyCommand(matching.Command{
		CommandID: "syn", Type: matching.CmdSyntheticBook, Now: now,
		SynAsks: []orderbook.SyntheticLevel{{PriceMinor: 300000, Quantity: 10}},
		SynBids: []orderbook.SyntheticLevel{{PriceMinor: 290000, Quantity: 10}},
	})

	// STOP_MARKET buy trigger @ 299000 must NOT match immediately while last price=295000
	eng.ApplyCommand(matching.Command{CommandID: "tick0", Type: matching.CmdPriceTick, LastPriceMinor: 295000, Now: now})
	stopRes := eng.ApplyCommand(matching.Command{
		CommandID: "sub-stop", Type: matching.CmdSubmit, OrderID: "stop-1", UserID: "u1", AccountID: "a1",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeStopMarket, Quantity: 4, StopPriceMinor: 299000, Now: now,
	})
	if stopRes.OrderStatus != matching.StatusOpen || len(stopRes.Trades) != 0 {
		t.Fatalf("stop order should remain resting untriggered, got %+v", stopRes)
	}

	// Duplicate command must return Duplicate=true without re-executing
	dupRes := eng.ApplyCommand(matching.Command{
		CommandID: "sub-stop", Type: matching.CmdSubmit, OrderID: "stop-1", UserID: "u1", AccountID: "a1",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeStopMarket, Quantity: 4, StopPriceMinor: 299000, Now: now,
	})
	if !dupRes.Duplicate {
		t.Fatal("expected duplicate=true on repeated command_id")
	}

	// STOP_LIMIT buy trigger @ 299500 limit 300000
	eng.ApplyCommand(matching.Command{
		CommandID: "sub-stoplim", Type: matching.CmdSubmit, OrderID: "stop-lim-1", UserID: "u1", AccountID: "a1",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeStopLimit, Quantity: 3, StopPriceMinor: 299500, PriceMinor: 300000, Now: now,
	})

	// Price gap up to 300500 triggers both stop-1 and stop-lim-1
	tickRes := eng.ApplyCommand(matching.Command{CommandID: "tick1", Type: matching.CmdPriceTick, LastPriceMinor: 300500, Now: now})
	if len(tickRes.Trades) != 2 {
		t.Fatalf("expected 2 triggered stop trades on price gap, got %d (%+v)", len(tickRes.Trades), tickRes)
	}

	// Resting limit order cancellation & modification priority tests
	eng.ApplyCommand(matching.Command{
		CommandID: "l1", Type: matching.CmdSubmit, OrderID: "lim-1", UserID: "u1", AccountID: "a1",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 10, PriceMinor: 292000, Now: now,
	})
	eng.ApplyCommand(matching.Command{
		CommandID: "l2", Type: matching.CmdSubmit, OrderID: "lim-2", UserID: "u2", AccountID: "a2",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 5, PriceMinor: 292000, Now: now,
	})
	// Reduce lim-1 qty in place -> keeps FIFO priority ahead of lim-2
	modSame := eng.ApplyCommand(matching.Command{
		CommandID: "m1", Type: matching.CmdModify, OrderID: "lim-1", Quantity: 6, PriceMinor: 292000, Now: now,
	})
	if !modSame.Accepted || modSame.RemainingQuantity != 6 {
		t.Fatalf("expected modified lim-1 remaining=6, got %+v", modSame)
	}
	// Cancel lim-2 and verify double-cancel fails cleanly
	cxl := eng.ApplyCommand(matching.Command{CommandID: "x1", Type: matching.CmdCancel, OrderID: "lim-2", Now: now})
	if !cxl.Accepted || cxl.OrderStatus != matching.StatusCancelled {
		t.Fatalf("cancel failed: %+v", cxl)
	}
	cxl2 := eng.ApplyCommand(matching.Command{CommandID: "x2", Type: matching.CmdCancel, OrderID: "lim-2", Now: now})
	if cxl2.Accepted {
		t.Fatal("expected second cancel of terminal order to be rejected")
	}

	// Snapshot export + restore preserves exact orderbook and sequences
	exp := now.Add(time.Minute)
	eng.ApplyCommand(matching.Command{
		CommandID: "l3", Type: matching.CmdSubmit, OrderID: "lim-exp", UserID: "u3", AccountID: "a3",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 4, PriceMinor: 291000, ExpiresAt: &exp, Now: now,
	})
	snap := eng.ExportSnapshot()
	restored, err := matching.RestoreFromSnapshot(snap)
	if err != nil {
		t.Fatalf("RestoreFromSnapshot: %v", err)
	}
	// Advancing clock expires lim-exp deterministically on both original and restored engine
	origExp := eng.ApplyCommand(matching.Command{CommandID: "tick-exp", Type: matching.CmdPriceTick, LastPriceMinor: 292000, Now: exp.Add(time.Second)})
	restExp := restored.ApplyCommand(matching.Command{CommandID: "tick-exp", Type: matching.CmdPriceTick, LastPriceMinor: 292000, Now: exp.Add(time.Second)})
	if len(origExp.OrderUpdates) != 1 || len(restExp.OrderUpdates) != 1 ||
		origExp.OrderUpdates[0].OrderID != "lim-exp" || restExp.OrderUpdates[0].OrderID != "lim-exp" {
		t.Fatalf("snapshot recovery diverged on expiration: orig=%+v rest=%+v", origExp, restExp)
	}
	assertInvariants(t, restored)
}

func BenchmarkMatchingEngineLimitAndMatch(b *testing.B) {
	eng := newTestEngine()
	now := time.Now().UTC()
	for i := 0; b.Loop(); i++ {
		side := orderbook.SideSell
		if i%2 == 1 {
			side = orderbook.SideBuy
		}
		eng.ApplyCommand(matching.Command{
			CommandID:  fmt.Sprintf("b-cmd-%d", i),
			Type:       matching.CmdSubmit,
			OrderID:    fmt.Sprintf("b-ord-%d", i),
			UserID:     "u1",
			AccountID:  "a1",
			Side:       side,
			OrderType:  orderbook.OrderTypeLimit,
			Quantity:   10,
			PriceMinor: 295000 + int64((i%5)*5),
			Now:        now,
		})
	}
}

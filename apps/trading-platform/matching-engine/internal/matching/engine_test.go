package matching_test

import (
	"encoding/json"
	"fmt"
	"reflect"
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

func TestMarketBuyPriceCapAndSelfTradePreventionAndIdleTickSequence(t *testing.T) {
	eng := newTestEngine()
	now := time.Now().UTC()

	// Self resting sell at 295000 (u-self), third-party resting sell at 295500 (u-other), expensive sell at 310000 (u-exp).
	rSelf := eng.ApplyCommand(matching.Command{
		CommandID: "c-self-sell", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:RELIANCE",
		ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Currency: "INR",
		OrderID: "ord-self-sell", UserID: "u-self", AccountID: "acct-self",
		Side: orderbook.SideSell, OrderType: orderbook.OrderTypeLimit, Quantity: 5, PriceMinor: 295000, Now: now,
	})
	if rSelf.SequenceNumber != 1 || rSelf.OrderStatus != matching.StatusOpen {
		t.Fatalf("unexpected self sell: %+v", rSelf)
	}

	eng.ApplyCommand(matching.Command{
		CommandID: "c-other-sell", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:RELIANCE",
		ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Currency: "INR",
		OrderID: "ord-other-sell", UserID: "u-other", AccountID: "acct-other",
		Side: orderbook.SideSell, OrderType: orderbook.OrderTypeLimit, Quantity: 5, PriceMinor: 295500, Now: now,
	})
	eng.ApplyCommand(matching.Command{
		CommandID: "c-exp-sell", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:RELIANCE",
		ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Currency: "INR",
		OrderID: "ord-exp-sell", UserID: "u-exp", AccountID: "acct-exp",
		Side: orderbook.SideSell, OrderType: orderbook.OrderTypeLimit, Quantity: 5, PriceMinor: 310000, Now: now,
	})

	// Idle price tick must not consume a persisted sequence number.
	idle := eng.ApplyCommand(matching.Command{
		CommandID: "c-idle-tick", Type: matching.CmdPriceTick, InstrumentID: "NSE-SIM:RELIANCE",
		LastPriceMinor: 295500, Now: now.Add(time.Second),
	})
	if idle.SequenceNumber != 0 {
		t.Fatalf("expected idle price tick sequence 0, got %d", idle.SequenceNumber)
	}

	// u-self submits MARKET BUY qty=10 with MaxPriceMinor=300000:
	// - Must skip u-self's ask at 295000 (STP)
	// - Must fill u-other's ask at 295500 (5 shares)
	// - Must stop before u-exp's ask at 310000 (price cap) and cancel remaining 5 shares
	buy := eng.ApplyCommand(matching.Command{
		CommandID: "c-mkt-buy", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:RELIANCE",
		ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Currency: "INR",
		OrderID: "ord-mkt-buy", UserID: "u-self", AccountID: "acct-self",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeMarket, Quantity: 10, MaxPriceMinor: 300000, Now: now.Add(2 * time.Second),
	})
	if buy.SequenceNumber != 4 {
		t.Fatalf("expected contiguous sequence 4 after idle tick, got %d", buy.SequenceNumber)
	}
	if len(buy.Trades) != 1 || buy.Trades[0].SellerUserID != "u-other" || buy.Trades[0].PriceMinor != 295500 || buy.Trades[0].Quantity != 5 {
		t.Fatalf("unexpected STP/capped market buy trades: %+v", buy.Trades)
	}
	if buy.FilledQuantity != 5 || buy.RemainingQuantity != 5 || buy.OrderStatus != matching.StatusCancelled {
		t.Fatalf("unexpected market buy status: %+v", buy)
	}
	if buy.CumulativeNotionalMinor != 5*295500 {
		t.Fatalf("expected cumulative notional %d, got %d", 5*295500, buy.CumulativeNotionalMinor)
	}
	// Self resting order must still be intact on the book!
	if _, ok := eng.Book().Lookup("ord-self-sell"); !ok {
		t.Fatal("expected self resting order ord-self-sell to remain untouched on book")
	}
	assertInvariants(t, eng)
}

func TestApplyCommandWithUndoRollbackPreservesBookFIFOAndDedupeCache(t *testing.T) {
	now := time.Now().UTC()
	eng := matching.NewInstrumentEngine("NSE-SIM:RELIANCE", "NSE-SIM", "RELIANCE", "INR")

	eng.ApplyCommand(matching.Command{
		CommandID: "c1", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:RELIANCE",
		ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Currency: "INR",
		OrderID: "ask-1", UserID: "u1", AccountID: "a1",
		Side: orderbook.SideSell, OrderType: orderbook.OrderTypeLimit, Quantity: 4, PriceMinor: 10000, Now: now,
	})
	eng.ApplyCommand(matching.Command{
		CommandID: "c2", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:RELIANCE",
		ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Currency: "INR",
		OrderID: "ask-2", UserID: "u2", AccountID: "a2",
		Side: orderbook.SideSell, OrderType: orderbook.OrderTypeLimit, Quantity: 6, PriceMinor: 10000, Now: now.Add(time.Second),
	})

	// Cross both asks with an incoming BUY qty=8, then roll back via undo journal.
	res, undo := eng.ApplyCommandWithUndo(matching.Command{
		CommandID: "c3-cross", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:RELIANCE",
		ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Currency: "INR",
		OrderID: "bid-cross", UserID: "u3", AccountID: "a3",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 8, PriceMinor: 10000, Now: now.Add(2 * time.Second),
	})
	if len(res.Trades) != 2 {
		t.Fatalf("expected 2 trades before rollback, got %d", len(res.Trades))
	}

	eng.Rollback(undo)
	assertInvariants(t, eng)

	// Earlier commands must remain in dedupe cache after Rollback, while rolled-back command must not.
	dup1 := eng.ApplyCommand(matching.Command{CommandID: "c1", Type: matching.CmdSubmit})
	if !dup1.Duplicate {
		t.Fatal("expected c1 to remain cached in processedCmds after rollback")
	}

	// FIFO order at 10000 must still be ask-1 (4 qty) BEFORE ask-2 (6 qty).
	probe, _ := eng.ApplyCommandWithUndo(matching.Command{
		CommandID: "c4-probe", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:RELIANCE",
		ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Currency: "INR",
		OrderID: "bid-probe", UserID: "u4", AccountID: "a4",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 2, PriceMinor: 10000, Now: now.Add(3 * time.Second),
	})
	if len(probe.Trades) != 1 || probe.Trades[0].SellOrderID != "ask-1" || probe.Trades[0].Quantity != 2 {
		t.Fatalf("FIFO priority corrupted across rollback: %+v", probe.Trades)
	}
	assertInvariants(t, eng)
}

func TestSTPCancelsCrossingRemainderAndRollbackRestoresEvictedDedupeAndExpiredResting(t *testing.T) {
	now := time.Now().UTC()
	eng := matching.NewInstrumentEngine("NSE-SIM:RELIANCE", "NSE-SIM", "RELIANCE", "INR")

	// 1. User A rests SELL at 10000, then submits BUY LIMIT at 10500 -> cancelled (aggressor), book stays uncrossed.
	eng.ApplyCommand(matching.Command{
		CommandID: "stp-ask", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:RELIANCE",
		ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Currency: "INR",
		OrderID: "ask-a", UserID: "user-a", AccountID: "acct-a",
		Side: orderbook.SideSell, OrderType: orderbook.OrderTypeLimit, Quantity: 5, PriceMinor: 10000, Now: now,
	})
	cross := eng.ApplyCommand(matching.Command{
		CommandID: "stp-bid", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:RELIANCE",
		ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Currency: "INR",
		OrderID: "bid-a", UserID: "user-a", AccountID: "acct-a",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 5, PriceMinor: 10500, Now: now.Add(time.Second),
	})
	if cross.OrderStatus != matching.StatusCancelled || cross.FilledQuantity != 0 {
		t.Fatalf("expected crossing self BUY to cancel without crossing book, got %+v", cross)
	}
	assertInvariants(t, eng)

	// 2. Expired resting maker order is expired instead of matched when incoming order arrives.
	pastExp := now.Add(2 * time.Second)
	eng.ApplyCommand(matching.Command{
		CommandID: "exp-ask-cmd", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:RELIANCE",
		ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Currency: "INR",
		OrderID: "ask-exp", UserID: "user-b", AccountID: "acct-b",
		Side: orderbook.SideSell, OrderType: orderbook.OrderTypeLimit, Quantity: 3, PriceMinor: 9900,
		ExpiresAt: &pastExp, Now: now.Add(time.Second),
	})
	taker := eng.ApplyCommand(matching.Command{
		CommandID: "taker-cmd", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:RELIANCE",
		ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Currency: "INR",
		OrderID: "bid-c", UserID: "user-c", AccountID: "acct-c",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 3, PriceMinor: 9900, Now: now.Add(5 * time.Second),
	})
	if len(taker.Trades) != 0 || taker.OrderStatus != matching.StatusOpen {
		t.Fatalf("expected expired ask-exp to be expired rather than traded, got %+v", taker)
	}
	if _, stillResting := eng.Book().Lookup("ask-exp"); stillResting {
		t.Fatal("expected expired resting order ask-exp removed from book")
	}
	assertInvariants(t, eng)

	// 3. Rollback after filling 10,000-entry dedupe cache must restore the evicted entry.
	engDup := matching.NewInstrumentEngine("NSE-SIM:RELIANCE", "NSE-SIM", "RELIANCE", "INR")
	for i := 0; i < 10000; i++ {
		engDup.ApplyCommand(matching.Command{
			CommandID: fmt.Sprintf("fill-%d", i), Type: matching.CmdPriceTick,
			InstrumentID: "NSE-SIM:RELIANCE", LastPriceMinor: int64(10000 + (i % 100)), Now: now,
		})
	}
	_, undo := engDup.ApplyCommandWithUndo(matching.Command{
		CommandID: "overflow-cmd", Type: matching.CmdPriceTick,
		InstrumentID: "NSE-SIM:RELIANCE", LastPriceMinor: 10200, Now: now,
	})
	engDup.Rollback(undo)

	replayed := engDup.ApplyCommand(matching.Command{
		CommandID: "fill-0", Type: matching.CmdPriceTick, InstrumentID: "NSE-SIM:RELIANCE", Now: now,
	})
	if !replayed.Duplicate {
		t.Fatal("expected evicted fill-0 dedupe entry to be restored on Rollback")
	}
}

func TestModifyValidationExpiredSelfCrossAndPriceTickFlag(t *testing.T) {
	eng := matching.NewInstrumentEngine("NSE-SIM:RELIANCE", "NSE-SIM", "RELIANCE", "INR")
	now := time.Now().UTC()

	tickRes := eng.ApplyCommand(matching.Command{
		CommandID: "tick-1", Type: matching.CmdPriceTick,
		InstrumentID: "NSE-SIM:RELIANCE", LastPriceMinor: 10500, Now: now,
	})
	if !tickRes.Accepted || !tickRes.PriceUpdated {
		t.Fatalf("expected PriceUpdated=true on last market price update, got %+v", tickRes)
	}

	eng.ApplyCommand(matching.Command{
		CommandID: "s1", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:RELIANCE",
		ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Currency: "INR",
		OrderID: "ord-1", UserID: "user-1", AccountID: "acct-1",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 5, PriceMinor: 10000, Now: now,
	})
	badZero := eng.ApplyCommand(matching.Command{
		CommandID: "m-zero", Type: matching.CmdModify, InstrumentID: "NSE-SIM:RELIANCE",
		OrderID: "ord-1", Now: now,
	})
	if badZero.Accepted {
		t.Fatal("expected zero price/qty modify to be rejected")
	}
	badNeg := eng.ApplyCommand(matching.Command{
		CommandID: "m-neg", Type: matching.CmdModify, InstrumentID: "NSE-SIM:RELIANCE",
		OrderID: "ord-1", PriceMinor: -10, Now: now,
	})
	if badNeg.Accepted {
		t.Fatal("expected negative price modify to be rejected")
	}

	past := now.Add(-time.Minute)
	eng.ApplyCommand(matching.Command{
		CommandID: "self-exp-ask", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:RELIANCE",
		ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Currency: "INR",
		OrderID: "ask-self-exp", UserID: "user-2", AccountID: "acct-2",
		Side: orderbook.SideSell, OrderType: orderbook.OrderTypeLimit, Quantity: 4, PriceMinor: 10000,
		ExpiresAt: &past, Now: now.Add(-2 * time.Minute),
	})
	bidSameUser := eng.ApplyCommand(matching.Command{
		CommandID: "self-bid", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:RELIANCE",
		ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Currency: "INR",
		OrderID: "bid-self", UserID: "user-2", AccountID: "acct-2",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 4, PriceMinor: 10200, Now: now,
	})
	if !bidSameUser.Accepted || bidSameUser.OrderStatus != matching.StatusOpen {
		t.Fatalf("expected bid to accept when resting self ask is expired, got %+v", bidSameUser)
	}
}

func TestRestingBuyAndSellLimitsMatchWhenSyntheticBookCrosses(t *testing.T) {
	eng := matching.NewInstrumentEngine("NSE-SIM:RELIANCE", "NSE-SIM", "RELIANCE", "INR")
	now := time.Now().UTC()

	// Initial market around 2950.00 -> rest BUY LIMIT at 2940.00 (user 1) and SELL LIMIT at 2960.00 (user 2).
	eng.ApplyCommand(matching.Command{
		CommandID: "syn-0", Type: matching.CmdSyntheticBook, InstrumentID: "NSE-SIM:RELIANCE", Now: now,
		SynBids: []orderbook.SyntheticLevel{{PriceMinor: 294900, Quantity: 100}},
		SynAsks: []orderbook.SyntheticLevel{{PriceMinor: 295100, Quantity: 100}},
	})
	bRes := eng.ApplyCommand(matching.Command{
		CommandID: "rest-buy", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:RELIANCE",
		ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Currency: "INR",
		OrderID: "buy-lim-1", UserID: "u1", AccountID: "a1", ReservationID: "rb-1",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 10, PriceMinor: 294000, Now: now,
	})
	sRes := eng.ApplyCommand(matching.Command{
		CommandID: "rest-sell", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:RELIANCE",
		ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Currency: "INR",
		OrderID: "sell-lim-1", UserID: "u2", AccountID: "a2", ReservationID: "rs-1",
		Side: orderbook.SideSell, OrderType: orderbook.OrderTypeLimit, Quantity: 15, PriceMinor: 296000, Now: now,
	})
	if bRes.OrderStatus != matching.StatusOpen || sRes.OrderStatus != matching.StatusOpen {
		t.Fatalf("expected both resting orders OPEN, got buy=%s sell=%s", bRes.OrderStatus, sRes.OrderStatus)
	}

	// Synthetic book rallies up to 3600.00 -> resting SELL LIMIT at 2960.00 fills immediately at the crossing bid 3599.00!
	rallyRes := eng.ApplyCommand(matching.Command{
		CommandID: "syn-rally", Type: matching.CmdSyntheticBook, InstrumentID: "NSE-SIM:RELIANCE", Now: now.Add(time.Second),
		SynBids: []orderbook.SyntheticLevel{{PriceMinor: 359900, Quantity: 100}},
		SynAsks: []orderbook.SyntheticLevel{{PriceMinor: 360100, Quantity: 100}},
	})
	if len(rallyRes.Trades) != 1 || rallyRes.Trades[0].SellOrderID != "sell-lim-1" || rallyRes.Trades[0].Quantity != 15 || rallyRes.Trades[0].PriceMinor != 359900 {
		t.Fatalf("expected resting SELL LIMIT fill at crossing market bid 359900 qty=15, got %+v", rallyRes.Trades)
	}
	if len(rallyRes.OrderUpdates) != 1 || rallyRes.OrderUpdates[0].Status != matching.StatusFilled || rallyRes.OrderUpdates[0].AvgFillPriceMinor != 359900 {
		t.Fatalf("expected SELL LIMIT order FILLED update at 359900, got %+v", rallyRes.OrderUpdates)
	}
	if _, stillResting := eng.Book().Lookup("sell-lim-1"); stillResting {
		t.Fatal("expected sell-lim-1 removed from resting book after fill")
	}

	// Stock dumped by shock from 1750 -> 1100: resting BUY LIMIT at 1650 (<1700) MUST fill at dumped ask ~1100!
	eng.ApplyCommand(matching.Command{
		CommandID: "rest-buy-dip", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:RELIANCE",
		ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Currency: "INR",
		OrderID: "buy-lim-gap", UserID: "u3", AccountID: "a3", ReservationID: "rb-gap",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 4, PriceMinor: 165000, Now: now.Add(2 * time.Second),
	})
	dumpRes := eng.ApplyCommand(matching.Command{
		CommandID: "syn-dump", Type: matching.CmdSyntheticBook, InstrumentID: "NSE-SIM:RELIANCE", Now: now.Add(3 * time.Second),
		SynBids: []orderbook.SyntheticLevel{{PriceMinor: 109900, Quantity: 100}},
		SynAsks: []orderbook.SyntheticLevel{{PriceMinor: 110000, Quantity: 100}},
	})
	if len(dumpRes.Trades) != 2 {
		t.Fatalf("expected both resting BUY LIMITs (294000 & 165000) to fill at dumped ask 110000, got %+v", dumpRes.Trades)
	}
	for _, tr := range dumpRes.Trades {
		if tr.PriceMinor != 110000 {
			t.Fatalf("expected fill at dumped ask 110000 (price improvement), got %d", tr.PriceMinor)
		}
	}
	if _, stillResting := eng.Book().Lookup("buy-lim-1"); stillResting {
		t.Fatal("expected buy-lim-1 removed from resting book after fill")
	}
	if _, stillResting := eng.Book().Lookup("buy-lim-gap"); stillResting {
		t.Fatal("expected buy-lim-gap removed from resting book after fill")
	}
	assertInvariants(t, eng)
}

func TestPriceTickWithBookReplaysAndRollsBack(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	tick := func(id string, price, bid, ask int64) matching.Command {
		return matching.Command{
			CommandID: id, Type: matching.CmdPriceTick, LastPriceMinor: price, HasBook: true, Now: now,
			SynBids: []orderbook.SyntheticLevel{{PriceMinor: bid, Quantity: 100}},
			SynAsks: []orderbook.SyntheticLevel{{PriceMinor: ask, Quantity: 100}},
		}
	}
	cmds := []matching.Command{
		tick("t1", 48000, 48000, 48010),
		{CommandID: "limit", Type: matching.CmdSubmit, OrderID: "limit", UserID: "u2", AccountID: "a2",
			Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 10, PriceMinor: 46000, Now: now},
		{CommandID: "stop", Type: matching.CmdSubmit, OrderID: "stop", UserID: "u1", AccountID: "a1",
			Side: orderbook.SideSell, OrderType: orderbook.OrderTypeStopMarket, Quantity: 50, StopPriceMinor: 47500, Now: now},
		tick("t2", 48000, 47990, 48010), // same price, new book: still sequenced
		tick("t3", 45600, 45590, 45610),
	}

	live, replayed := newTestEngine(), newTestEngine()
	for i, cmd := range cmds {
		before := live.ExportSnapshot()
		_, undo := live.ApplyCommandWithUndo(cmd)
		live.Rollback(undo)
		if after := live.ExportSnapshot(); !reflect.DeepEqual(before, after) {
			t.Fatalf("%s: rollback mismatch:\nbefore %+v\nafter  %+v", cmd.CommandID, before, after)
		}
		res := live.ApplyCommand(cmd)
		if res.SequenceNumber != int64(i+1) {
			t.Fatalf("%s: want sequence %d, got %d", cmd.CommandID, i+1, res.SequenceNumber)
		}

		// Recovery replays the command from its JSON form in matching_commands.
		raw, err := json.Marshal(cmd)
		if err != nil {
			t.Fatal(err)
		}
		var stored matching.Command
		if err := json.Unmarshal(raw, &stored); err != nil {
			t.Fatal(err)
		}
		if got := replayed.ApplyCommand(stored); !reflect.DeepEqual(res, got) {
			t.Fatalf("%s: replay mismatch:\nlive   %+v\nreplay %+v", cmd.CommandID, res, got)
		}

		if cmd.CommandID == "t3" {
			// The resting buy takes the new ask first, then the stop sells into the new bid.
			if len(res.Trades) != 2 || res.Trades[0].PriceMinor != 45610 || res.Trades[1].PriceMinor != 45590 {
				t.Fatalf("unexpected trades: %+v", res.Trades)
			}
			assertInvariants(t, live, res.OrderUpdates...)
		}
	}
	if a, b := live.ExportSnapshot(), replayed.ExportSnapshot(); !reflect.DeepEqual(a, b) {
		t.Fatalf("replayed state differs:\nlive   %+v\nreplay %+v", a, b)
	}
}

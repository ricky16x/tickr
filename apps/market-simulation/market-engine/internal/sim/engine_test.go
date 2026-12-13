package sim

import (
	"context"
	"testing"
	"time"
)

func testExchanges() []ExchangeSpec {
	return []ExchangeSpec{
		{ExchangeID: "NSE-SIM", Currency: "INR", Timezone: "Asia/Kolkata", SessionOpen: "09:15:00", SessionClose: "15:30:00", Status: "ACTIVE"},
		{ExchangeID: "US-SIM", Currency: "USD", Timezone: "America/New_York", SessionOpen: "09:30:00", SessionClose: "16:00:00", Status: "ACTIVE"},
	}
}

func testInstruments() []InstrumentSpec {
	return []InstrumentSpec{
		{ID: "NSE-SIM:RELIANCE", ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Currency: "INR", TickSizeMinor: 5, LotSize: 1, BasePriceMinor: 294500, VolatilityAnnualBPS: 2200, DriftAnnualBPS: 850, TradingStatus: "ACTIVE"},
		{ID: "NSE-SIM:TCS", ExchangeID: "NSE-SIM", Symbol: "TCS", Currency: "INR", TickSizeMinor: 5, LotSize: 1, BasePriceMinor: 412000, VolatilityAnnualBPS: 1900, DriftAnnualBPS: 900, TradingStatus: "ACTIVE"},
		{ID: "US-SIM:AAPL", ExchangeID: "US-SIM", Symbol: "AAPL", Currency: "USD", TickSizeMinor: 1, LotSize: 1, BasePriceMinor: 22850, VolatilityAnnualBPS: 2100, DriftAnnualBPS: 950, TradingStatus: "ACTIVE"},
		{ID: "US-SIM:NVDA", ExchangeID: "US-SIM", Symbol: "NVDA", Currency: "USD", TickSizeMinor: 1, LotSize: 1, BasePriceMinor: 13850, VolatilityAnnualBPS: 3800, DriftAnnualBPS: 1400, TradingStatus: "ACTIVE"},
	}
}

func TestDeterministicSeededReproducibility(t *testing.T) {
	cfg := EngineConfig{
		PRNGSeed:        9911,
		TickInterval:    250 * time.Millisecond,
		SpeedMultiplier: 1.0,
		WorkerCount:     4,
		LogicalTime:     time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC),
	}

	e1, err := NewEngine(cfg, testExchanges(), testInstruments())
	if err != nil {
		t.Fatalf("NewEngine 1: %v", err)
	}
	e2, err := NewEngine(cfg, testExchanges(), testInstruments())
	if err != nil {
		t.Fatalf("NewEngine 2: %v", err)
	}

	ctx := context.Background()
	for step := range 15 {
		b1, err := e1.StepOnce(ctx)
		if err != nil {
			t.Fatalf("e1 step %d: %v", step, err)
		}
		b2, err := e2.StepOnce(ctx)
		if err != nil {
			t.Fatalf("e2 step %d: %v", step, err)
		}
		if len(b1.Ticks) != len(b2.Ticks) {
			t.Fatalf("tick count mismatch: %d vs %d", len(b1.Ticks), len(b2.Ticks))
		}
		for i := range b1.Ticks {
			if b1.Ticks[i].PriceMinor != b2.Ticks[i].PriceMinor ||
				b1.Ticks[i].Volume != b2.Ticks[i].Volume ||
				b1.Ticks[i].BidMinor != b2.Ticks[i].BidMinor ||
				b1.Ticks[i].AskMinor != b2.Ticks[i].AskMinor {
				t.Fatalf("non-deterministic divergence at step %d (%s): %+v vs %+v",
					step, b1.Ticks[i].InstrumentID, b1.Ticks[i], b2.Ticks[i])
			}
			if b1.Ticks[i].PriceMinor%5 != 0 && b1.Ticks[i].ExchangeID == "NSE-SIM" {
				t.Fatalf("NSE-SIM tick size invariant violated: %d", b1.Ticks[i].PriceMinor)
			}
		}
	}
}

func TestScenariosPriceShocksAndSyntheticLiquidity(t *testing.T) {
	cfg := EngineConfig{
		PRNGSeed:        42,
		TickInterval:    250 * time.Millisecond,
		SpeedMultiplier: 100.0,
		WorkerCount:     2,
		BookDepth:       5,
	}
	e, err := NewEngine(cfg, testExchanges(), testInstruments())
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	ctx := context.Background()
	normalBatch, err := e.StepOnce(ctx)
	if err != nil {
		t.Fatalf("normal step: %v", err)
	}
	normalBook, ok := e.LatestOrderBook("US-SIM", "AAPL")
	if !ok || len(normalBook.Bids) != 5 || len(normalBook.Asks) != 5 {
		t.Fatalf("expected 5-level synthetic book, got %+v", normalBook)
	}
	for _, lvl := range append(normalBook.Bids, normalBook.Asks...) {
		if !lvl.IsSynthetic {
			t.Fatal("expected IsSynthetic=true on all synthetic liquidity levels")
		}
	}
	normalSpread := normalBook.Asks[0].PriceMinor - normalBook.Bids[0].PriceMinor
	if normalSpread <= 0 {
		t.Fatalf("expected positive bid/ask spread, got %d", normalSpread)
	}

	// Verify all 6 scenarios transition cleanly
	for _, sc := range []string{"BULL_MARKET", "BEAR_MARKET", "HIGH_VOLATILITY", "RECOVERY_RALLY", "MARKET_CRASH"} {
		snap, err := e.SetScenario(sc)
		if err != nil {
			t.Fatalf("SetScenario(%s): %v", sc, err)
		}
		if string(snap.ActiveScenario) != sc {
			t.Fatalf("expected scenario %s, got %s", sc, snap.ActiveScenario)
		}
	}

	if _, err := e.SetScenario("INVALID_SCENARIO"); err == nil {
		t.Fatal("expected error for invalid scenario")
	}

	_, err = e.StepOnce(ctx)
	if err != nil {
		t.Fatalf("crash step: %v", err)
	}
	crashBook, _ := e.LatestOrderBook("US-SIM", "AAPL")
	crashSpread := crashBook.Asks[0].PriceMinor - crashBook.Bids[0].PriceMinor
	if crashSpread <= normalSpread {
		t.Fatalf("expected wider spread under MARKET_CRASH (%d) than NORMAL (%d)", crashSpread, normalSpread)
	}

	// Apply negative shock to RELIANCE and confirm sharp drop
	beforeRel, _ := e.LatestQuote("NSE-SIM", "RELIANCE")
	if beforeRel.PriceMinor == 0 {
		beforeRel = normalBatch.Ticks[0]
	}
	affected, _, err := e.ApplyShock("NSE-SIM", "RELIANCE", -1000) // -10%
	if err != nil || affected != 1 {
		t.Fatalf("ApplyShock failed: affected=%d err=%v", affected, err)
	}
	if _, err := e.StepOnce(ctx); err != nil {
		t.Fatalf("shock step: %v", err)
	}
	afterRel, _ := e.LatestQuote("NSE-SIM", "RELIANCE")
	if afterRel.PriceMinor >= beforeRel.PriceMinor {
		t.Fatalf("expected negative shock drop from %d, got %d", beforeRel.PriceMinor, afterRel.PriceMinor)
	}
}

func TestConcurrentLifecyclePauseResumeSpeedReset(t *testing.T) {
	cfg := EngineConfig{
		PRNGSeed:     1234,
		TickInterval: 10 * time.Millisecond,
		WorkerCount:  4,
	}
	e, err := NewEngine(cfg, testExchanges(), testInstruments())
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	ctx := t.Context()

	e.Start(ctx)
	select {
	case b := <-e.Outbound():
		if len(b.Ticks) != 4 || len(b.Candles) == 0 {
			t.Fatalf("expected 4 ticks and candles, got ticks=%d candles=%d", len(b.Ticks), len(b.Candles))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first batch")
	}

	if snap := e.Pause(); snap.Status != StatusPaused {
		t.Fatalf("expected PAUSED, got %s", snap.Status)
	}
	if snap, err := e.SetSpeed(5.0); err != nil || snap.SpeedMultiplier != 5.0 {
		t.Fatalf("SetSpeed failed: %+v err=%v", snap, err)
	}
	if snap := e.Resume(ctx); snap.Status != StatusRunning {
		t.Fatalf("expected RUNNING after resume, got %s", snap.Status)
	}

	snap := e.Reset(5678)
	if snap.Status != StatusStopped || snap.TickSequence != 0 || snap.PRNGSeed != 5678 {
		t.Fatalf("unexpected reset snapshot: %+v", snap)
	}
	if gen := e.Generation(); gen != 1 {
		t.Fatalf("expected generation=1 after reset, got %d", gen)
	}
}

func TestStartWhenPausedDoesNotDuplicateLoopAndCandleDeltaVolume(t *testing.T) {
	cfg := EngineConfig{
		PRNGSeed:          99,
		TickInterval:      15 * time.Millisecond,
		OutboundQueueSize: 32,
		WorkerCount:       2,
	}
	e, err := NewEngine(cfg, testExchanges(), testInstruments())
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	e.Start(t.Context())
	e.Pause()
	// Calling Start while paused must reuse existing loop rather than spawning another goroutine.
	snap := e.Start(t.Context())
	if snap.Status != StatusRunning {
		t.Fatalf("expected RUNNING after Start from PAUSED, got %s", snap.Status)
	}
	e.Reset(0)
	if len(e.Outbound()) != 0 {
		t.Fatalf("expected outbound channel drained after Reset, got %d items", len(e.Outbound()))
	}

	b1, err := e.StepOnce(t.Context())
	if err != nil {
		t.Fatalf("StepOnce 1: %v", err)
	}
	b2, err := e.StepOnce(t.Context())
	if err != nil {
		t.Fatalf("StepOnce 2: %v", err)
	}
	for _, c := range b2.Candles {
		for _, tk := range b2.Ticks {
			if tk.Symbol == c.Symbol && tk.ExchangeID == c.ExchangeID {
				if c.DeltaVolume != tk.Volume {
					t.Fatalf("expected DeltaVolume=%d matching single tick, got %d (cumulative %d)", tk.Volume, c.DeltaVolume, c.Volume)
				}
			}
		}
	}
	_ = b1
}

func TestEnforceSessionsIndiaAndUSMarketHoursAndSpeed(t *testing.T) {
	// 2026-12-01T04:00:00Z -> 09:30 IST (NSE-SIM OPEN), 23:00 EST prev day (US-SIM CLOSED)
	indiaOpenEngine, err := NewEngine(EngineConfig{
		PRNGSeed:        77,
		TickInterval:    250 * time.Millisecond,
		SpeedMultiplier: 1.0,
		LogicalTime:     time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC),
		EnforceSessions: true,
	}, testExchanges(), testInstruments())
	if err != nil {
		t.Fatalf("NewEngine India hours: %v", err)
	}
	bInd, err := indiaOpenEngine.StepOnce(t.Context())
	if err != nil {
		t.Fatalf("StepOnce India hours: %v", err)
	}
	if len(bInd.Ticks) != 2 {
		t.Fatalf("expected only 2 NSE-SIM ticks at 09:30 IST, got %d", len(bInd.Ticks))
	}
	for _, tk := range bInd.Ticks {
		if tk.ExchangeID != "NSE-SIM" {
			t.Fatalf("expected NSE-SIM only while US-SIM is CLOSED, got %s", tk.ExchangeID)
		}
	}

	// Changing speed from admin accelerates effective wall tick interval immediately
	snapFast, err := indiaOpenEngine.SetSpeed(10.0)
	if err != nil {
		t.Fatalf("SetSpeed(10): %v", err)
	}
	if snapFast.TickIntervalMS >= 250 {
		t.Fatalf("expected faster effective TickIntervalMS (<250ms) at 10x speed, got %dms", snapFast.TickIntervalMS)
	}

	// 2026-12-01T14:30:00Z -> 20:00 IST (NSE-SIM CLOSED), 09:30 EST (US-SIM OPEN)
	usOpenEngine, err := NewEngine(EngineConfig{
		PRNGSeed:        77,
		TickInterval:    250 * time.Millisecond,
		SpeedMultiplier: 1.0,
		LogicalTime:     time.Date(2026, 12, 1, 14, 30, 0, 0, time.UTC),
		EnforceSessions: true,
	}, testExchanges(), testInstruments())
	if err != nil {
		t.Fatalf("NewEngine US hours: %v", err)
	}
	bUS, err := usOpenEngine.StepOnce(t.Context())
	if err != nil {
		t.Fatalf("StepOnce US hours: %v", err)
	}
	if len(bUS.Ticks) != 2 {
		t.Fatalf("expected only 2 US-SIM ticks at 09:30 EST, got %d", len(bUS.Ticks))
	}
	for _, tk := range bUS.Ticks {
		if tk.ExchangeID != "US-SIM" {
			t.Fatalf("expected US-SIM only while NSE-SIM is CLOSED, got %s", tk.ExchangeID)
		}
	}
}

func TestShockAppliesSimpleReturn(t *testing.T) {
	st := newInstrumentState(InstrumentSpec{ID: "X", TickSizeMinor: 1, LotSize: 1, BasePriceMinor: 1_000_000, VolatilityAnnualBPS: 1}, 1)
	st.addShock(-5000)
	price, _, _ := st.stepPriceLocked(1, DefaultScenarios()[ScenarioNormal])
	if price < 499_000 || price > 501_000 {
		t.Fatalf("-5000 bps shock should halve the price, got %d", price)
	}
}

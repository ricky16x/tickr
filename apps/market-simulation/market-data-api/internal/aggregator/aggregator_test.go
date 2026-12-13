package aggregator

import (
	"testing"
	"time"
)

func TestQuoteAggregatorDeduplicationOutOfOrderAndStaleness(t *testing.T) {
	now := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	qa := NewQuoteAggregator(10 * time.Second)
	qa.nowFn = func() time.Time { return now }
	qa.SetReferencePrice("NSE-SIM:RELIANCE", 10000)

	q1, applied := qa.Apply(QuoteUpdate{
		EventID:        "evt-1",
		InstrumentID:   "NSE-SIM:RELIANCE",
		ExchangeID:     "NSE-SIM",
		Symbol:         "RELIANCE",
		Currency:       "INR",
		PriceMinor:     10200,
		BidMinor:       10195,
		AskMinor:       10205,
		Volume:         500,
		TickSequence:   1,
		Scenario:       "NORMAL",
		SimulationTime: now,
	})
	if !applied || q1.PriceChangeMinor != 200 || q1.ChangePercent != "2.00%" {
		t.Fatalf("unexpected first quote: %+v applied=%v", q1, applied)
	}

	// Duplicate event_id rejected
	if _, ok := qa.Apply(QuoteUpdate{EventID: "evt-1", InstrumentID: "NSE-SIM:RELIANCE", PriceMinor: 10300, TickSequence: 2}); ok {
		t.Fatal("expected duplicate event_id to be rejected")
	}

	// Out-of-order sequence rejected
	if _, ok := qa.Apply(QuoteUpdate{EventID: "evt-old", InstrumentID: "NSE-SIM:RELIANCE", PriceMinor: 9900, TickSequence: 1, SimulationTime: now.Add(time.Second)}); ok {
		t.Fatal("expected out-of-order sequence to be rejected")
	}

	// Fresh vs stale indicator
	got, ok := qa.Get("NSE-SIM:RELIANCE")
	if !ok || got.IsStale {
		t.Fatalf("expected fresh quote, got %+v", got)
	}

	now = now.Add(15 * time.Second)
	got, ok = qa.Get("NSE-SIM:RELIANCE")
	if !ok || !got.IsStale {
		t.Fatalf("expected stale quote after threshold, got %+v", got)
	}
}

func TestCandleAggregatorTimezonesAndReconstruction(t *testing.T) {
	// 2026-12-01 18:29 UTC = 2026-12-01 23:59 IST; 18:31 UTC = 2026-12-02 00:01 IST (crosses IST day boundary!)
	t1 := time.Date(2026, 12, 1, 18, 29, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 1, 18, 29, 30, 0, time.UTC)
	t3 := time.Date(2026, 12, 1, 18, 31, 0, 0, time.UTC)

	ticks := []QuoteUpdate{
		{InstrumentID: "NSE-SIM:TCS", ExchangeID: "NSE-SIM", Symbol: "TCS", Currency: "INR", PriceMinor: 400000, Volume: 10, TickSequence: 1, SimulationTime: t1},
		{InstrumentID: "NSE-SIM:TCS", ExchangeID: "NSE-SIM", Symbol: "TCS", Currency: "INR", PriceMinor: 401000, Volume: 20, TickSequence: 2, SimulationTime: t2},
		{InstrumentID: "NSE-SIM:TCS", ExchangeID: "NSE-SIM", Symbol: "TCS", Currency: "INR", PriceMinor: 399500, Volume: 15, TickSequence: 3, SimulationTime: t3},
	}

	bars1d, err := ReconstructFromTicks(ticks, "Asia/Kolkata", "1d")
	if err != nil {
		t.Fatalf("ReconstructFromTicks 1d: %v", err)
	}
	if len(bars1d) != 2 {
		t.Fatalf("expected 2 daily IST candles across 18:30 UTC boundary, got %d: %+v", len(bars1d), bars1d)
	}
	if bars1d[0].OpenMinor != 400000 || bars1d[0].HighMinor != 401000 || bars1d[0].CloseMinor != 401000 || bars1d[0].Volume != 30 {
		t.Fatalf("unexpected first daily candle: %+v", bars1d[0])
	}

	bars30m, err := ReconstructFromTicks(ticks, "Asia/Kolkata", "30m")
	if err != nil || len(bars30m) != 2 {
		t.Fatalf("expected 2 30m candles, got %d err=%v", len(bars30m), err)
	}
}

func TestOrderBookManagerValidation(t *testing.T) {
	mgr := NewOrderBookManager()

	// Crossed book rejected
	if _, ok := mgr.Apply(OrderBookSnapshot{
		InstrumentID: "US-SIM:AAPL",
		Bids:         []SyntheticBookLevel{{PriceMinor: 10000, Quantity: 10}},
		Asks:         []SyntheticBookLevel{{PriceMinor: 9999, Quantity: 10}},
	}); ok {
		t.Fatal("expected crossed book to be rejected")
	}

	snap, ok := mgr.Apply(OrderBookSnapshot{
		InstrumentID:   "US-SIM:AAPL",
		ExchangeID:     "US-SIM",
		Symbol:         "AAPL",
		Currency:       "USD",
		Sequence:       5,
		Bids:           []SyntheticBookLevel{{PriceMinor: 10000, Quantity: 10, IsSynthetic: false}},
		Asks:           []SyntheticBookLevel{{PriceMinor: 10005, Quantity: 10, IsSynthetic: false}},
		SimulationTime: time.Now().UTC(),
	})
	if !ok || !snap.Bids[0].IsSynthetic || !snap.Asks[0].IsSynthetic {
		t.Fatalf("expected valid synthetic book with forced IsSynthetic=true, got %+v ok=%v", snap, ok)
	}
}

func TestAggregatorsRecoverAfterSimulationReset(t *testing.T) {
	now := time.Date(2026, 12, 2, 4, 0, 0, 0, time.UTC)
	reset := time.Date(2026, 12, 1, 4, 0, 1, 0, time.UTC)

	qa := NewQuoteAggregator(time.Minute)
	qa.Apply(QuoteUpdate{InstrumentID: "I", PriceMinor: 100, TickSequence: 900, SimulationTime: now})
	// Tick 1 was missed; tick 2 must still be accepted.
	if _, ok := qa.Apply(QuoteUpdate{InstrumentID: "I", PriceMinor: 90, TickSequence: 2, SimulationTime: reset}); !ok {
		t.Fatal("quote rejected after simulation reset")
	}

	mgr := NewOrderBookManager()
	book := func(at time.Time) OrderBookSnapshot {
		return OrderBookSnapshot{
			InstrumentID: "I", SimulationTime: at,
			Bids: []SyntheticBookLevel{{PriceMinor: 99, Quantity: 1}},
			Asks: []SyntheticBookLevel{{PriceMinor: 101, Quantity: 1}},
		}
	}
	mgr.Apply(book(now))
	if _, ok := mgr.Apply(book(now.Add(-time.Second))); ok {
		t.Fatal("slightly late book must still be rejected")
	}
	if _, ok := mgr.Apply(book(reset)); !ok {
		t.Fatal("order book rejected after simulation reset")
	}
}

func TestCandleEndMatchesUTCBuckets(t *testing.T) {
	open := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	if end, err := CandleEnd(open, "1h"); err != nil || !end.Equal(open.Add(time.Hour)) {
		t.Fatalf("1h end = %v err=%v", end, err)
	}
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if end, err := CandleEnd(day, "1d"); err != nil || !end.Equal(day.AddDate(0, 0, 1)) {
		t.Fatalf("1d end = %v err=%v", end, err)
	}
}

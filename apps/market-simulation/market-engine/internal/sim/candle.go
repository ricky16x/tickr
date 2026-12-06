package sim

import (
	"sync"
	"time"
)

type candleKey struct {
	instrumentID string
	interval     string
}

var candleIntervals = []struct {
	name     string
	duration time.Duration
}{
	{name: "1m", duration: time.Minute},
	{name: "5m", duration: 5 * time.Minute},
	{name: "15m", duration: 15 * time.Minute},
	{name: "30m", duration: 30 * time.Minute},
	{name: "1h", duration: time.Hour},
	{name: "1d", duration: 24 * time.Hour},
}

// candleAggregator builds and updates OHLCV candles from simulated ticks.
type candleAggregator struct {
	mu     sync.Mutex
	active map[candleKey]*Candle
}

func newCandleAggregator() *candleAggregator {
	return &candleAggregator{
		active: make(map[candleKey]*Candle),
	}
}

func (a *candleAggregator) reset() {
	a.mu.Lock()
	defer a.mu.Unlock()
	clear(a.active)
}

func (a *candleAggregator) recordTick(t Tick) []Candle {
	a.mu.Lock()
	defer a.mu.Unlock()

	updated := make([]Candle, 0, len(candleIntervals))
	for _, iv := range candleIntervals {
		openTime := t.LogicalTime.UTC().Truncate(iv.duration)
		key := candleKey{instrumentID: t.InstrumentID, interval: iv.name}
		cur, ok := a.active[key]
		if !ok || !cur.OpenTime.Equal(openTime) {
			cur = &Candle{
				ExchangeID: t.ExchangeID,
				Symbol:     t.Symbol,
				Currency:   t.Currency,
				Interval:   iv.name,
				OpenTime:   openTime,
				OpenMinor:  t.PriceMinor,
				HighMinor:  t.PriceMinor,
				LowMinor:   t.PriceMinor,
				CloseMinor: t.PriceMinor,
				Volume:     t.Volume,
				TickCount:  1,
			}
			a.active[key] = cur
		} else {
			if t.PriceMinor > cur.HighMinor {
				cur.HighMinor = t.PriceMinor
			}
			if t.PriceMinor < cur.LowMinor {
				cur.LowMinor = t.PriceMinor
			}
			cur.CloseMinor = t.PriceMinor
			cur.Volume += t.Volume
			cur.TickCount++
		}
		snap := *cur
		snap.DeltaVolume = t.Volume
		updated = append(updated, snap)
	}
	return updated
}

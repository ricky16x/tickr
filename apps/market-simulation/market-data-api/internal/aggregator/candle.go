package aggregator

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

// SupportedCandleIntervals lists all intervals supported by Phase 3 candle aggregation.
var SupportedCandleIntervals = []string{"1m", "5m", "15m", "30m", "1h", "1d"}

// CandleBar represents an OHLCV candlestick with explicit start and end boundaries.
type CandleBar struct {
	InstrumentID string    `json:"instrument_id"`
	ExchangeID   string    `json:"exchange_id"`
	Symbol       string    `json:"symbol"`
	Currency     string    `json:"currency"`
	Interval     string    `json:"interval"`
	OpenTime     time.Time `json:"open_time"`
	EndTime      time.Time `json:"end_time"`
	OpenMinor    int64     `json:"open_minor"`
	HighMinor    int64     `json:"high_minor"`
	LowMinor     int64     `json:"low_minor"`
	CloseMinor   int64     `json:"close_minor"`
	Volume       int64     `json:"volume"`
	TickCount    int32     `json:"tick_count"`
}

type candleKey struct {
	instrumentID string
	interval     string
}

// CandleAggregator builds timezone-aware OHLCV candles and supports reconstruction from historical ticks.
type CandleAggregator struct {
	mu      sync.RWMutex
	lastSeq map[string]int64
	active  map[candleKey]*CandleBar
}

// NewCandleAggregator creates an empty CandleAggregator.
func NewCandleAggregator() *CandleAggregator {
	return &CandleAggregator{
		lastSeq: make(map[string]int64),
		active:  make(map[candleKey]*CandleBar),
	}
}

// ApplyTick updates active candles for all supported intervals using the exchange timezone.
func (c *CandleAggregator) ApplyTick(u QuoteUpdate, timezone string) ([]CandleBar, error) {
	if u.InstrumentID == "" || u.PriceMinor <= 0 {
		return nil, fmt.Errorf("invalid quote update")
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if prevSeq, ok := c.lastSeq[u.InstrumentID]; ok && u.TickSequence > 0 && u.TickSequence <= prevSeq {
		return nil, nil
	}
	c.lastSeq[u.InstrumentID] = u.TickSequence

	out := make([]CandleBar, 0, len(SupportedCandleIntervals))
	for _, iv := range SupportedCandleIntervals {
		openAt, endAt, err := CandleWindow(u.SimulationTime, timezone, iv)
		if err != nil {
			return nil, err
		}
		k := candleKey{instrumentID: u.InstrumentID, interval: iv}
		bar, ok := c.active[k]
		if !ok || !bar.OpenTime.Equal(openAt) {
			bar = &CandleBar{
				InstrumentID: u.InstrumentID,
				ExchangeID:   u.ExchangeID,
				Symbol:       u.Symbol,
				Currency:     u.Currency,
				Interval:     iv,
				OpenTime:     openAt,
				EndTime:      endAt,
				OpenMinor:    u.PriceMinor,
				HighMinor:    u.PriceMinor,
				LowMinor:     u.PriceMinor,
				CloseMinor:   u.PriceMinor,
				Volume:       u.Volume,
				TickCount:    1,
			}
			c.active[k] = bar
		} else {
			if u.PriceMinor > bar.HighMinor {
				bar.HighMinor = u.PriceMinor
			}
			if u.PriceMinor < bar.LowMinor {
				bar.LowMinor = u.PriceMinor
			}
			bar.CloseMinor = u.PriceMinor
			bar.Volume += u.Volume
			bar.TickCount++
		}
		out = append(out, *bar)
	}
	return out, nil
}

// Reset clears active candle state.
func (c *CandleAggregator) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.lastSeq)
	clear(c.active)
}

// CandleWindow computes the UTC [openTime, endTime) boundaries for a simulation timestamp
// aligned to the exchange timezone (especially critical for 1d daily candles).
func CandleWindow(simTime time.Time, timezone, interval string) (time.Time, time.Time, error) {
	loc := time.UTC
	if timezone != "" {
		loaded, err := time.LoadLocation(timezone)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("load timezone %q: %w", timezone, err)
		}
		loc = loaded
	}

	local := simTime.In(loc)
	switch interval {
	case "1m":
		open := local.Truncate(time.Minute)
		return open.UTC(), open.Add(time.Minute).UTC(), nil
	case "5m":
		open := local.Truncate(5 * time.Minute)
		return open.UTC(), open.Add(5 * time.Minute).UTC(), nil
	case "15m":
		open := local.Truncate(15 * time.Minute)
		return open.UTC(), open.Add(15 * time.Minute).UTC(), nil
	case "30m":
		open := local.Truncate(30 * time.Minute)
		return open.UTC(), open.Add(30 * time.Minute).UTC(), nil
	case "1h":
		open := time.Date(local.Year(), local.Month(), local.Day(), local.Hour(), 0, 0, 0, loc)
		return open.UTC(), open.Add(time.Hour).UTC(), nil
	case "1d":
		open := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
		return open.UTC(), open.AddDate(0, 0, 1).UTC(), nil
	default:
		return time.Time{}, time.Time{}, fmt.Errorf("unsupported interval %q", interval)
	}
}

// CandleEnd returns the exclusive end of a candle produced by market-engine, whose buckets are
// UTC-aligned. Re-deriving the window in the exchange timezone would misplace 1h candles for
// half-hour offsets (IST) and every 1d candle.
func CandleEnd(openTime time.Time, interval string) (time.Time, error) {
	_, end, err := CandleWindow(openTime, "UTC", interval)
	return end, err
}

// ReconstructFromTicks deterministically rebuilds OHLCV candles from persisted historical ticks.
func ReconstructFromTicks(ticks []QuoteUpdate, timezone, interval string) ([]CandleBar, error) {
	if len(ticks) == 0 {
		return nil, nil
	}

	sorted := make([]QuoteUpdate, len(ticks))
	copy(sorted, ticks)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].TickSequence != sorted[j].TickSequence {
			return sorted[i].TickSequence < sorted[j].TickSequence
		}
		return sorted[i].SimulationTime.Before(sorted[j].SimulationTime)
	})

	bars := make([]CandleBar, 0)
	var lastSeq int64
	for _, t := range sorted {
		if t.TickSequence > 0 && t.TickSequence <= lastSeq {
			continue
		}
		lastSeq = t.TickSequence

		openAt, endAt, err := CandleWindow(t.SimulationTime, timezone, interval)
		if err != nil {
			return nil, err
		}

		n := len(bars)
		if n == 0 || !bars[n-1].OpenTime.Equal(openAt) {
			bars = append(bars, CandleBar{
				InstrumentID: t.InstrumentID,
				ExchangeID:   t.ExchangeID,
				Symbol:       t.Symbol,
				Currency:     t.Currency,
				Interval:     interval,
				OpenTime:     openAt,
				EndTime:      endAt,
				OpenMinor:    t.PriceMinor,
				HighMinor:    t.PriceMinor,
				LowMinor:     t.PriceMinor,
				CloseMinor:   t.PriceMinor,
				Volume:       t.Volume,
				TickCount:    1,
			})
			continue
		}

		cur := &bars[n-1]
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
	return bars, nil
}

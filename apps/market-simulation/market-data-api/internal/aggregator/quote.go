// Package aggregator implements sequence-ordered quote, candle, and order-book aggregation
// for the TICKR Market Data distribution layer.
package aggregator

import (
	"fmt"
	"sync"
	"time"
)

// resetRegression is how far the simulation clock must jump back before an update is treated as an
// administrative reset rather than a late delivery.
const resetRegression = time.Minute

func clockWasReset(cur, next time.Time) bool {
	return !next.IsZero() && next.Before(cur.Add(-resetRegression))
}

// QuoteUpdate represents an incoming quote/tick event normalized for aggregation.
type QuoteUpdate struct {
	EventID        string    `json:"event_id"`
	InstrumentID   string    `json:"instrument_id"`
	ExchangeID     string    `json:"exchange_id"`
	Symbol         string    `json:"symbol"`
	Currency       string    `json:"currency"`
	PriceMinor     int64     `json:"price_minor"`
	BidMinor       int64     `json:"bid_minor"`
	AskMinor       int64     `json:"ask_minor"`
	Volume         int64     `json:"volume"`
	TickSequence   int64     `json:"tick_sequence"`
	Scenario       string    `json:"scenario"`
	SimulationTime time.Time `json:"simulation_time"`
}

// AggregatedQuote holds the latest aggregated quote state for an instrument.
type AggregatedQuote struct {
	InstrumentID        string    `json:"instrument_id"`
	ExchangeID          string    `json:"exchange_id"`
	Symbol              string    `json:"symbol"`
	Currency            string    `json:"currency"`
	ReferencePriceMinor int64     `json:"reference_price_minor"`
	LastPriceMinor      int64     `json:"last_price_minor"`
	BidMinor            int64     `json:"bid_minor"`
	AskMinor            int64     `json:"ask_minor"`
	PriceChangeMinor    int64     `json:"price_change_minor"`
	ChangePercent       string    `json:"change_percent"`
	Volume              int64     `json:"volume"`
	CumulativeVolume    int64     `json:"cumulative_volume"`
	TickSequence        int64     `json:"tick_sequence"`
	Scenario            string    `json:"scenario"`
	SimulationTime      time.Time `json:"simulation_time"`
	UpdatedAt           time.Time `json:"updated_at"`
	IsStale             bool      `json:"is_stale"`
}

// QuoteAggregator maintains consistent, sequence-ordered quotes with deduplication and staleness tracking.
type QuoteAggregator struct {
	mu             sync.RWMutex
	staleThreshold time.Duration
	nowFn          func() time.Time
	refs           map[string]int64
	quotes         map[string]AggregatedQuote
	seenEvents     map[string]struct{}
	seenOrder      []string
	maxSeen        int
}

// NewQuoteAggregator creates a QuoteAggregator with the given staleness threshold.
func NewQuoteAggregator(staleThreshold time.Duration) *QuoteAggregator {
	if staleThreshold <= 0 {
		staleThreshold = 15 * time.Second
	}
	return &QuoteAggregator{
		staleThreshold: staleThreshold,
		nowFn:          time.Now,
		refs:           make(map[string]int64),
		quotes:         make(map[string]AggregatedQuote),
		seenEvents:     make(map[string]struct{}),
		maxSeen:        10000,
	}
}

// SetReferencePrice sets the session/base reference price for price-change calculations.
func (q *QuoteAggregator) SetReferencePrice(instrumentID string, refMinor int64) {
	if refMinor <= 0 {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.refs[instrumentID] = refMinor
}

// Apply ingests a QuoteUpdate, rejecting duplicate event IDs and out-of-order sequences.
// Returns (aggregatedQuote, true) when state was updated, or (zero, false) when ignored.
func (q *QuoteAggregator) Apply(u QuoteUpdate) (AggregatedQuote, bool) {
	if u.InstrumentID == "" || u.PriceMinor <= 0 {
		return AggregatedQuote{}, false
	}

	q.mu.Lock()
	defer q.mu.Unlock()

	if u.EventID != "" {
		if _, dup := q.seenEvents[u.EventID]; dup {
			return AggregatedQuote{}, false
		}
		q.recordEventIDLocked(u.EventID)
	}

	cur, exists := q.quotes[u.InstrumentID]
	if exists && u.TickSequence > 0 && cur.TickSequence > 0 {
		// Reject duplicate or out-of-order sequences unless the simulation clearly restarted. Tick 1 may
		// have been missed, so a large clock regression counts as a restart too.
		if u.TickSequence <= cur.TickSequence {
			restarted := (u.TickSequence == 1 && u.SimulationTime.Before(cur.SimulationTime)) ||
				clockWasReset(cur.SimulationTime, u.SimulationTime)
			if !restarted {
				return AggregatedQuote{}, false
			}
			cur.CumulativeVolume = 0
		}
	}

	ref := q.refs[u.InstrumentID]
	if ref <= 0 {
		ref = u.PriceMinor
		q.refs[u.InstrumentID] = ref
	}

	changeMinor := u.PriceMinor - ref
	pct := 0.0
	if ref > 0 {
		pct = (float64(changeMinor) / float64(ref)) * 100.0
	}

	cumVol := cur.CumulativeVolume + u.Volume
	agg := AggregatedQuote{
		InstrumentID:        u.InstrumentID,
		ExchangeID:          u.ExchangeID,
		Symbol:              u.Symbol,
		Currency:            u.Currency,
		ReferencePriceMinor: ref,
		LastPriceMinor:      u.PriceMinor,
		BidMinor:            u.BidMinor,
		AskMinor:            u.AskMinor,
		PriceChangeMinor:    changeMinor,
		ChangePercent:       fmt.Sprintf("%.2f%%", pct),
		Volume:              u.Volume,
		CumulativeVolume:    cumVol,
		TickSequence:        u.TickSequence,
		Scenario:            u.Scenario,
		SimulationTime:      u.SimulationTime,
		UpdatedAt:           q.nowFn().UTC(),
		IsStale:             false,
	}
	q.quotes[u.InstrumentID] = agg
	return agg, true
}

// Get returns the latest aggregated quote and evaluates staleness relative to now.
func (q *QuoteAggregator) Get(instrumentID string) (AggregatedQuote, bool) {
	q.mu.RLock()
	defer q.mu.RUnlock()
	agg, ok := q.quotes[instrumentID]
	if !ok {
		return AggregatedQuote{}, false
	}
	if q.nowFn().UTC().Sub(agg.UpdatedAt) > q.staleThreshold {
		agg.IsStale = true
	}
	return agg, true
}

// Reset clears sequence and cached quote state (e.g., upon simulation reset).
func (q *QuoteAggregator) Reset() {
	q.mu.Lock()
	defer q.mu.Unlock()
	clear(q.quotes)
	clear(q.seenEvents)
	q.seenOrder = q.seenOrder[:0]
}

func (q *QuoteAggregator) recordEventIDLocked(id string) {
	if len(q.seenOrder) >= q.maxSeen {
		evict := q.seenOrder[0]
		delete(q.seenEvents, evict)
		q.seenOrder = q.seenOrder[1:]
	}
	q.seenEvents[id] = struct{}{}
	q.seenOrder = append(q.seenOrder, id)
}

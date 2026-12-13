package aggregator

import (
	"sync"
	"time"
)

// SyntheticBookLevel represents one synthetic liquidity price level.
type SyntheticBookLevel struct {
	PriceMinor  int64 `json:"price_minor"`
	Quantity    int64 `json:"quantity"`
	IsSynthetic bool  `json:"is_synthetic"`
}

// OrderBookSnapshot holds a sequence-ordered synthetic order-book snapshot.
type OrderBookSnapshot struct {
	InstrumentID   string               `json:"instrument_id"`
	ExchangeID     string               `json:"exchange_id"`
	Symbol         string               `json:"symbol"`
	Currency       string               `json:"currency"`
	Sequence       int64                `json:"sequence"`
	Bids           []SyntheticBookLevel `json:"bids"`
	Asks           []SyntheticBookLevel `json:"asks"`
	SimulationTime time.Time            `json:"simulation_time"`
}

// OrderBookManager tracks latest valid synthetic order book snapshots per instrument.
type OrderBookManager struct {
	mu    sync.RWMutex
	books map[string]OrderBookSnapshot
}

// NewOrderBookManager constructs an OrderBookManager.
func NewOrderBookManager() *OrderBookManager {
	return &OrderBookManager{
		books: make(map[string]OrderBookSnapshot),
	}
}

// Apply stores a snapshot if it passes validation and advances sequence/timestamp ordering.
func (m *OrderBookManager) Apply(snap OrderBookSnapshot) (OrderBookSnapshot, bool) {
	if snap.InstrumentID == "" || len(snap.Bids) == 0 || len(snap.Asks) == 0 {
		return OrderBookSnapshot{}, false
	}
	// Ensure synthetic flag is preserved and top bid < top ask
	if snap.Bids[0].PriceMinor >= snap.Asks[0].PriceMinor {
		return OrderBookSnapshot{}, false
	}
	for i := range snap.Bids {
		snap.Bids[i].IsSynthetic = true
	}
	for i := range snap.Asks {
		snap.Asks[i].IsSynthetic = true
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if cur, ok := m.books[snap.InstrumentID]; ok {
		if snap.Sequence > 0 && cur.Sequence > 0 && snap.Sequence <= cur.Sequence {
			return OrderBookSnapshot{}, false
		}
		if snap.Sequence == 0 && !snap.SimulationTime.After(cur.SimulationTime) &&
			!clockWasReset(cur.SimulationTime, snap.SimulationTime) {
			return OrderBookSnapshot{}, false
		}
	}

	m.books[snap.InstrumentID] = snap
	return snap, true
}

// Get retrieves the latest synthetic snapshot for instrumentID.
func (m *OrderBookManager) Get(instrumentID string) (OrderBookSnapshot, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	b, ok := m.books[instrumentID]
	return b, ok
}

// Reset clears stored snapshots.
func (m *OrderBookManager) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	clear(m.books)
}

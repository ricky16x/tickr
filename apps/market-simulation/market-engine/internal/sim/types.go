// Package sim implements deterministic synthetic market simulation, GBM price generation,
// market scenarios, synthetic market-maker order books, and candle aggregation.
package sim

import (
	"fmt"
	"time"
)

// Status represents the simulation lifecycle state.
type Status string

const (
	StatusStopped Status = "STOPPED"
	StatusRunning Status = "RUNNING"
	StatusPaused  Status = "PAUSED"
)

// Scenario represents supported market regime configurations.
type Scenario string

const (
	ScenarioNormal         Scenario = "NORMAL"
	ScenarioBullMarket     Scenario = "BULL_MARKET"
	ScenarioBearMarket     Scenario = "BEAR_MARKET"
	ScenarioHighVolatility Scenario = "HIGH_VOLATILITY"
	ScenarioMarketCrash    Scenario = "MARKET_CRASH"
	ScenarioRecoveryRally  Scenario = "RECOVERY_RALLY"
)

// ScenarioParams holds numerical modifiers for a market scenario.
type ScenarioParams struct {
	Code                 Scenario
	DriftOffsetBPS       int32
	VolatilityMultiplier float64
	SpreadMultiplier     float64
	LiquidityMultiplier  float64
}

// DefaultScenarios returns the canonical configuration for all six TICKR scenarios.
func DefaultScenarios() map[Scenario]ScenarioParams {
	return map[Scenario]ScenarioParams{
		ScenarioNormal:         {Code: ScenarioNormal, DriftOffsetBPS: 0, VolatilityMultiplier: 1.00, SpreadMultiplier: 1.00, LiquidityMultiplier: 1.00},
		ScenarioBullMarket:     {Code: ScenarioBullMarket, DriftOffsetBPS: 1800, VolatilityMultiplier: 0.90, SpreadMultiplier: 0.85, LiquidityMultiplier: 1.25},
		ScenarioBearMarket:     {Code: ScenarioBearMarket, DriftOffsetBPS: -1800, VolatilityMultiplier: 1.25, SpreadMultiplier: 1.30, LiquidityMultiplier: 0.80},
		ScenarioHighVolatility: {Code: ScenarioHighVolatility, DriftOffsetBPS: 0, VolatilityMultiplier: 2.20, SpreadMultiplier: 2.00, LiquidityMultiplier: 0.55},
		ScenarioMarketCrash:    {Code: ScenarioMarketCrash, DriftOffsetBPS: -5500, VolatilityMultiplier: 3.00, SpreadMultiplier: 3.20, LiquidityMultiplier: 0.30},
		ScenarioRecoveryRally:  {Code: ScenarioRecoveryRally, DriftOffsetBPS: 3200, VolatilityMultiplier: 1.50, SpreadMultiplier: 1.20, LiquidityMultiplier: 0.95},
	}
}

// ParseScenario validates and normalizes a scenario string.
func ParseScenario(raw string) (Scenario, error) {
	s := Scenario(raw)
	if _, ok := DefaultScenarios()[s]; !ok {
		return "", fmt.Errorf("unsupported market scenario %q", raw)
	}
	return s, nil
}

// ExchangeSpec defines a simulated exchange and its trading session window.
type ExchangeSpec struct {
	ExchangeID   string
	Currency     string
	Timezone     string
	SessionOpen  string
	SessionClose string
	Status       string
}

// InstrumentSpec defines simulation parameters for a single instrument.
type InstrumentSpec struct {
	ID                  string
	ExchangeID          string
	Symbol              string
	Currency            string
	TickSizeMinor       int64
	LotSize             int64
	BasePriceMinor      int64
	InitialPriceMinor   int64 // Restored last price on restart; defaults to BasePriceMinor
	VolatilityAnnualBPS int32
	DriftAnnualBPS      int32
	TradingStatus       string
}

// BookLevel represents a single price level in a synthetic order book.
// Synthetic liquidity is always flagged with IsSynthetic=true and never backs real user accounts.
type BookLevel struct {
	PriceMinor  int64 `json:"price_minor"`
	Quantity    int64 `json:"quantity"`
	IsSynthetic bool  `json:"is_synthetic"`
}

// OrderBook represents a point-in-time synthetic bid/ask market depth snapshot.
type OrderBook struct {
	ExchangeID     string      `json:"exchange_id"`
	Symbol         string      `json:"symbol"`
	Currency       string      `json:"currency"`
	Bids           []BookLevel `json:"bids"`
	Asks           []BookLevel `json:"asks"`
	SimulationTime time.Time   `json:"simulation_time"`
}

// Tick captures a single simulated price, quote, and volume event for an instrument.
type Tick struct {
	TickID       string    `json:"tick_id"`
	InstrumentID string    `json:"instrument_id"`
	ExchangeID   string    `json:"exchange_id"`
	Symbol       string    `json:"symbol"`
	Currency     string    `json:"currency"`
	TickSequence int64     `json:"tick_sequence"`
	LogicalTime  time.Time `json:"logical_time"`
	PriceMinor   int64     `json:"price_minor"`
	BidMinor     int64     `json:"bid_minor"`
	AskMinor     int64     `json:"ask_minor"`
	Volume       int64     `json:"volume"`
	Scenario     Scenario  `json:"scenario"`
}

// Candle captures an aggregated OHLCV bar for an instrument and interval.
type Candle struct {
	ExchangeID   string    `json:"exchange_id"`
	Symbol       string    `json:"symbol"`
	Currency     string    `json:"currency"`
	Interval     string    `json:"interval"`
	OpenTime     time.Time `json:"open_time"`
	OpenMinor    int64     `json:"open_minor"`
	HighMinor    int64     `json:"high_minor"`
	LowMinor     int64     `json:"low_minor"`
	CloseMinor   int64     `json:"close_minor"`
	Volume      int64 `json:"volume"`
	DeltaVolume int64 `json:"-"`
	TickCount   int32 `json:"tick_count"`
}

// SessionChange records a transition in an exchange's trading session state.
type SessionChange struct {
	ExchangeID  string    `json:"exchange_id"`
	PrevState   string    `json:"prev_state"`
	NewState    string    `json:"new_state"`
	LogicalTime time.Time `json:"logical_time"`
}

// ScenarioChange records a market scenario transition.
type ScenarioChange struct {
	PrevScenario Scenario  `json:"prev_scenario"`
	NewScenario  Scenario  `json:"new_scenario"`
	LogicalTime  time.Time `json:"logical_time"`
}

// TickBatch bundles all artifacts emitted by one simulation clock step.
type TickBatch struct {
	TickSequence   int64
	Generation     uint64 `json:"-"`
	LogicalTime    time.Time
	ActiveScenario Scenario
	Ticks          []Tick
	OrderBooks     []OrderBook
	Candles        []Candle
	SessionChanges []SessionChange
}

// StatusSnapshot describes current simulation state safely across goroutines.
type StatusSnapshot struct {
	Status            Status
	SpeedMultiplier   float64
	TickIntervalMS    int64
	ActiveScenario    Scenario
	PRNGSeed          int64
	TickSequence      int64
	LogicalTime       time.Time
	ActiveInstruments int
}

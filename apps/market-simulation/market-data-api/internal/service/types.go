// Package service defines domain DTOs, interfaces, and decimal formatting for market-data-api.
package service

import (
	"context"
	"fmt"
	"time"
)

// ExchangeDTO describes an exchange returned by the Market Data API.
type ExchangeDTO struct {
	ExchangeID   string `json:"exchange_id"`
	Name         string `json:"name"`
	Currency     string `json:"currency"`
	Timezone     string `json:"timezone"`
	SessionOpen  string `json:"session_open"`
	SessionClose string `json:"session_close"`
	Status       string `json:"status"`
}

// InstrumentDTO describes an instrument returned by the Market Data API.
type InstrumentDTO struct {
	ID                  string `json:"id"`
	ExchangeID          string `json:"exchange_id"`
	Symbol              string `json:"symbol"`
	Name                string `json:"name"`
	Sector              string `json:"sector"`
	Currency            string `json:"currency"`
	TickSizeMinor       int64  `json:"tick_size_minor"`
	LotSize             int64  `json:"lot_size"`
	BasePriceMinor      int64  `json:"base_price_minor"`
	BasePrice           string `json:"base_price"`
	VolatilityAnnualBPS int32  `json:"volatility_annual_bps"`
	DriftAnnualBPS      int32  `json:"drift_annual_bps"`
	TradingStatus       string `json:"trading_status"`
}

// QuoteDTO represents a quote with both integer minor units and exact decimal string prices.
type QuoteDTO struct {
	ExchangeID       string    `json:"exchange_id"`
	Symbol           string    `json:"symbol"`
	Currency         string    `json:"currency"`
	LastPriceMinor   int64     `json:"last_price_minor"`
	LastPrice        string    `json:"last_price"`
	BidPriceMinor    int64     `json:"bid_price_minor"`
	BidPrice         string    `json:"bid_price"`
	AskPriceMinor    int64     `json:"ask_price_minor"`
	AskPrice         string    `json:"ask_price"`
	PriceChangeMinor int64     `json:"price_change_minor"`
	PriceChange      string    `json:"price_change"`
	ChangePercent    string    `json:"change_percent"`
	Volume           int64     `json:"volume"`
	TickSequence     int64     `json:"tick_sequence"`
	Scenario         string    `json:"scenario"`
	SimulationTime   time.Time `json:"simulation_time"`
	IsStale          bool      `json:"is_stale"`
}

// CandleDTO represents an OHLCV candlestick bar.
type CandleDTO struct {
	ExchangeID string    `json:"exchange_id"`
	Symbol     string    `json:"symbol"`
	Currency   string    `json:"currency"`
	Interval   string    `json:"interval"`
	OpenTime   time.Time `json:"open_time"`
	EndTime    time.Time `json:"end_time"`
	OpenMinor  int64     `json:"open_minor"`
	Open       string    `json:"open"`
	HighMinor  int64     `json:"high_minor"`
	High       string    `json:"high"`
	LowMinor   int64     `json:"low_minor"`
	Low        string    `json:"low"`
	CloseMinor int64     `json:"close_minor"`
	Close      string    `json:"close"`
	Volume     int64     `json:"volume"`
	TickCount  int32     `json:"tick_count"`
}

// OrderBookLevelDTO represents one price level in a synthetic order book.
type OrderBookLevelDTO struct {
	PriceMinor  int64  `json:"price_minor"`
	Price       string `json:"price"`
	Quantity    int64  `json:"quantity"`
	IsSynthetic bool   `json:"is_synthetic"`
}

// OrderBookDTO represents market depth for an instrument.
type OrderBookDTO struct {
	ExchangeID     string              `json:"exchange_id"`
	Symbol         string              `json:"symbol"`
	Currency       string              `json:"currency"`
	Sequence       int64               `json:"sequence"`
	Bids           []OrderBookLevelDTO `json:"bids"`
	Asks           []OrderBookLevelDTO `json:"asks"`
	SimulationTime time.Time           `json:"simulation_time"`
}

// MarketSessionDTO describes exchange session status.
type MarketSessionDTO struct {
	ExchangeID   string    `json:"exchange_id"`
	Timezone     string    `json:"timezone"`
	SessionOpen  string    `json:"session_open"`
	SessionClose string    `json:"session_close"`
	State        string    `json:"state"`
	LogicalTime  time.Time `json:"logical_time"`
}

// HistoryQuery defines pagination and time-range filters for historical quotes and candles.
type HistoryQuery struct {
	ExchangeID string
	Symbol     string
	Interval   string
	Limit      int
	Offset     int
	From       *time.Time
	To         *time.Time
}

// Repository abstracts read access for market-data-api.
type Repository interface {
	ListExchanges(ctx context.Context) ([]ExchangeDTO, error)
	ListInstruments(ctx context.Context, exchangeID, status string) ([]InstrumentDTO, error)
	GetInstrument(ctx context.Context, exchangeID, symbol string) (InstrumentDTO, error)
	GetQuote(ctx context.Context, exchangeID, symbol string) (QuoteDTO, error)
	GetQuoteHistory(ctx context.Context, q HistoryQuery) ([]QuoteDTO, int, error)
	GetCandles(ctx context.Context, q HistoryQuery) ([]CandleDTO, error)
	GetOrderBook(ctx context.Context, exchangeID, symbol string, depth int) (OrderBookDTO, error)
	GetSessions(ctx context.Context, exchangeID string) ([]MarketSessionDTO, error)
}

// FormatMinor formats integer minor units (scale 2) as an exact decimal string without floats.
func FormatMinor(minor int64) string {
	sign := ""
	abs := minor
	if abs < 0 {
		sign = "-"
		abs = -abs
	}
	return fmt.Sprintf("%s%d.%02d", sign, abs/100, abs%100)
}

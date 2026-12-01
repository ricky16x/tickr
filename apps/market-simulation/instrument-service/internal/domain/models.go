// Package domain defines exchanges, instruments, and timezone-aware market session evaluation.
package domain

import (
	"fmt"
	"strings"
	"time"
)

// Exchange represents a simulated stock exchange configuration.
type Exchange struct {
	ExchangeID   string `json:"exchange_id"`
	Name         string `json:"name"`
	Currency     string `json:"currency"`
	Timezone     string `json:"timezone"`
	SessionOpen  string `json:"session_open"`  // HH:MM:SS
	SessionClose string `json:"session_close"` // HH:MM:SS
	Status       string `json:"status"`
}

// Instrument represents a tradeable simulated equity instrument.
type Instrument struct {
	ID                  string `json:"id"`
	ExchangeID          string `json:"exchange_id"`
	Symbol              string `json:"symbol"`
	Name                string `json:"name"`
	Sector              string `json:"sector"`
	Currency            string `json:"currency"`
	TickSizeMinor       int64  `json:"tick_size_minor"`
	LotSize             int64  `json:"lot_size"`
	BasePriceMinor      int64  `json:"base_price_minor"`
	VolatilityAnnualBPS int32  `json:"volatility_annual_bps"`
	DriftAnnualBPS      int32  `json:"drift_annual_bps"`
	TradingStatus       string `json:"trading_status"`
}

// MarketSession captures the evaluated session state for an exchange at a logical timestamp.
type MarketSession struct {
	ExchangeID   string    `json:"exchange_id"`
	Timezone     string    `json:"timezone"`
	SessionOpen  string    `json:"session_open"`
	SessionClose string    `json:"session_close"`
	State        string    `json:"state"`
	LogicalTime  time.Time `json:"logical_time"`
}

// UpdateInstrumentParams holds mutable configuration fields for an instrument.
type UpdateInstrumentParams struct {
	InstrumentID        string
	TradingStatus       string
	VolatilityAnnualBPS int32
	DriftAnnualBPS      int32
	TickSizeMinor       int64
	LotSize             int64
}

// EvaluateSessionState computes PRE_OPEN, OPEN, HALTED, or CLOSED for an exchange
// at logicalTime in its configured IANA timezone.
func EvaluateSessionState(ex Exchange, logicalTime time.Time) (string, error) {
	if strings.EqualFold(ex.Status, "MAINTENANCE") || strings.EqualFold(ex.Status, "DISABLED") {
		return "HALTED", nil
	}

	loc, err := time.LoadLocation(ex.Timezone)
	if err != nil {
		return "", fmt.Errorf("load timezone %q: %w", ex.Timezone, err)
	}
	local := logicalTime.In(loc)

	switch local.Weekday() {
	case time.Saturday, time.Sunday:
		return "CLOSED", nil
	}

	openSec, err := parseHMS(ex.SessionOpen)
	if err != nil {
		return "", fmt.Errorf("parse session open %q: %w", ex.SessionOpen, err)
	}
	closeSec, err := parseHMS(ex.SessionClose)
	if err != nil {
		return "", fmt.Errorf("parse session close %q: %w", ex.SessionClose, err)
	}

	nowSec := local.Hour()*3600 + local.Minute()*60 + local.Second()
	preOpenStart := openSec - 15*60 // 15-minute pre-open window

	switch {
	case nowSec >= openSec && nowSec < closeSec:
		return "OPEN", nil
	case nowSec >= preOpenStart && nowSec < openSec:
		return "PRE_OPEN", nil
	default:
		return "CLOSED", nil
	}
}

func parseHMS(v string) (int, error) {
	t, err := time.Parse("15:04:05", strings.TrimSpace(v))
	if err != nil {
		t, err = time.Parse("15:04", strings.TrimSpace(v))
		if err != nil {
			return 0, err
		}
	}
	return t.Hour()*3600 + t.Minute()*60 + t.Second(), nil
}

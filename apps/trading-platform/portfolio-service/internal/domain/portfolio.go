// Package domain implements deterministic fixed-point portfolio position accounting,
// weighted-average acquisition cost, and realized/unrealized P&L valuation.
package domain

import (
	"fmt"
	"math/big"
	"time"

	apperrors "tickr/pkg/errors"
	"tickr/pkg/money"
)

// Position represents authoritative settled holdings for one account & instrument.
type Position struct {
	AccountID        string
	UserID           string
	InstrumentID     string
	ExchangeID       string
	Symbol           string
	Currency         string
	TotalQuantity    int64
	ReservedQuantity int64
	AvgCostMinor     int64
	TotalCostMinor   int64
	RealizedPnLMinor int64
	UpdatedAt        time.Time
}

// PositionValuation augments a Position with mark-to-market price and P&L figures.
type PositionValuation struct {
	Position
	AvailableQuantity int64
	MarketPriceMinor  int64
	MarketValueMinor  int64
	UnrealizedPnLMinor int64
}

// CashBalance captures authoritative ledger balances for one trading account.
type CashBalance struct {
	AccountID      string
	UserID         string
	Currency       money.Currency
	AvailableMinor int64
	ReservedMinor  int64
	TotalMinor     int64
	Status         string
}

// AccountSummary aggregates cash, holdings market value, cost basis, P&L, and total equity.
type AccountSummary struct {
	AccountID           string
	UserID              string
	Currency            money.Currency
	CashAvailableMinor  int64
	CashReservedMinor   int64
	CashTotalMinor      int64
	HoldingsMarketMinor int64
	TotalCostBasisMinor int64
	RealizedPnLMinor    int64
	UnrealizedPnLMinor  int64
	TotalEquityMinor    int64
	OpenPositionsCount  int
}

// ApplyBuyFill computes the updated position state after settling a BUY execution.
// TotalCostMinor accumulates exact executed notionals so partial fills never compound rounding error.
func ApplyBuyFill(pos Position, fillQty, fillPriceMinor int64) (Position, error) {
	if fillQty <= 0 || fillPriceMinor <= 0 {
		return pos, apperrors.New(apperrors.CodeInvalidArgument, "buy fill quantity and price must be positive")
	}
	notional, err := money.New(fillPriceMinor, money.Currency(pos.Currency))
	if err != nil {
		return pos, err
	}
	tradeCost, err := notional.MulQuantity(fillQty)
	if err != nil {
		return pos, err
	}
	newQty := pos.TotalQuantity + fillQty
	newTotalCost := pos.TotalCostMinor + tradeCost.MinorUnits
	if newTotalCost < pos.TotalCostMinor {
		return pos, fmt.Errorf("buy fill cost overflow")
	}
	pos.TotalQuantity = newQty
	pos.TotalCostMinor = newTotalCost
	pos.AvgCostMinor = newTotalCost / newQty
	return pos, nil
}

// ApplySellFill computes the updated position and realized P&L delta after settling a SELL execution.
// ReservedQuantity is released alongside settled shares to prevent double release on subsequent cancels.
func ApplySellFill(pos Position, fillQty, fillPriceMinor int64) (Position, int64, error) {
	if fillQty <= 0 || fillPriceMinor <= 0 {
		return pos, 0, apperrors.New(apperrors.CodeInvalidArgument, "sell fill quantity and price must be positive")
	}
	if fillQty > pos.TotalQuantity {
		return pos, 0, apperrors.New(apperrors.CodeConflict, fmt.Sprintf("sell fill qty %d exceeds held quantity %d", fillQty, pos.TotalQuantity))
	}
	proceedsMoney, err := money.Money{MinorUnits: fillPriceMinor, Currency: money.Currency(pos.Currency)}.MulQuantity(fillQty)
	if err != nil {
		return pos, 0, apperrors.New(apperrors.CodeInvalidArgument, "sell fill proceeds overflow int64")
	}

	var costRemoved int64
	remainingQty := pos.TotalQuantity - fillQty
	if remainingQty == 0 {
		costRemoved = pos.TotalCostMinor
		pos.TotalCostMinor = 0
		pos.AvgCostMinor = 0
	} else {
		// Exact integer proportional cost basis relief; use arbitrary precision to avoid int64 multiplication overflow.
		var num, den, rem big.Int
		num.Mul(big.NewInt(pos.TotalCostMinor), big.NewInt(fillQty))
		den.SetInt64(pos.TotalQuantity)
		num.QuoRem(&num, &den, &rem)
		if !num.IsInt64() {
			return pos, 0, apperrors.New(apperrors.CodeInvalidArgument, "sell fill cost relief overflows int64")
		}
		costRemoved = num.Int64()
		pos.TotalCostMinor -= costRemoved
		pos.AvgCostMinor = pos.TotalCostMinor / remainingQty
	}

	proceeds := proceedsMoney.MinorUnits
	realizedDelta := proceeds - costRemoved

	pos.TotalQuantity = remainingQty
	pos.ReservedQuantity = max(0, pos.ReservedQuantity-fillQty)
	pos.RealizedPnLMinor += realizedDelta
	return pos, realizedDelta, nil
}

// EvaluatePosition computes mark-to-market value and unrealized P&L using fixed-point integer minor units.
// When marketPriceMinor <= 0, AvgCostMinor is used as a conservative mark.
func EvaluatePosition(pos Position, marketPriceMinor int64) PositionValuation {
	avail := max(0, pos.TotalQuantity-pos.ReservedQuantity)
	effectivePrice := marketPriceMinor
	if effectivePrice <= 0 {
		effectivePrice = pos.AvgCostMinor
	}
	mktVal := pos.TotalQuantity * effectivePrice
	unrealized := mktVal - pos.TotalCostMinor
	if pos.TotalQuantity == 0 {
		mktVal = 0
		unrealized = 0
	}
	return PositionValuation{
		Position:           pos,
		AvailableQuantity:  avail,
		MarketPriceMinor:   effectivePrice,
		MarketValueMinor:   mktVal,
		UnrealizedPnLMinor: unrealized,
	}
}

// ComputeAccountSummary combines authoritative cash balances with valued instrument positions.
func ComputeAccountSummary(bal CashBalance, valuations []PositionValuation) AccountSummary {
	out := AccountSummary{
		AccountID:          bal.AccountID,
		UserID:             bal.UserID,
		Currency:           bal.Currency,
		CashAvailableMinor: bal.AvailableMinor,
		CashReservedMinor:  bal.ReservedMinor,
		CashTotalMinor:     bal.TotalMinor,
		TotalEquityMinor:   bal.TotalMinor,
	}
	for _, v := range valuations {
		if v.Currency != string(bal.Currency) {
			continue
		}
		out.HoldingsMarketMinor += v.MarketValueMinor
		out.TotalCostBasisMinor += v.TotalCostMinor
		out.RealizedPnLMinor += v.RealizedPnLMinor
		out.UnrealizedPnLMinor += v.UnrealizedPnLMinor
		if v.TotalQuantity > 0 {
			out.OpenPositionsCount++
		}
	}
	out.TotalEquityMinor = out.CashTotalMinor + out.HoldingsMarketMinor
	return out
}

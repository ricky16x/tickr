package domain

import (
	"testing"

	"tickr/pkg/money"
)

func TestPositionAverageCostPartialFillsAndRealizedUnrealizedPnL(t *testing.T) {
	pos := Position{
		AccountID:    "acct-1",
		UserID:       "user-1",
		InstrumentID: "NSE-SIM:RELIANCE",
		ExchangeID:   "NSE-SIM",
		Symbol:       "RELIANCE",
		Currency:     "INR",
	}

	// Buy 4 shares @ 100.00 INR (10000 minor) -> cost 40000, avg 10000
	var err error
	pos, err = ApplyBuyFill(pos, 4, 10000)
	if err != nil {
		t.Fatalf("buy 1 failed: %v", err)
	}
	// Buy 6 shares @ 110.00 INR (11000 minor) -> total qty 10, total cost 106000, avg 10600
	pos, err = ApplyBuyFill(pos, 6, 11000)
	if err != nil {
		t.Fatalf("buy 2 failed: %v", err)
	}
	if pos.TotalQuantity != 10 || pos.TotalCostMinor != 106000 || pos.AvgCostMinor != 10600 {
		t.Fatalf("unexpected position after 2 buys: %+v", pos)
	}

	// Simulate 7 shares reserved on a SELL order; fill 3 @ 120.00 INR (12000 minor)
	pos.ReservedQuantity = 7
	pos, realized1, err := ApplySellFill(pos, 3, 12000)
	if err != nil {
		t.Fatalf("sell 1 failed: %v", err)
	}
	// Cost removed = 106000 * 3 / 10 = 31800 -> proceeds 36000 -> realized +4200
	if realized1 != 4200 || pos.RealizedPnLMinor != 4200 || pos.TotalQuantity != 7 || pos.ReservedQuantity != 4 {
		t.Fatalf("unexpected partial sell state: pos=%+v realized1=%d", pos, realized1)
	}

	// Evaluate mark-to-market @ 115.00 INR (11500 minor): market val = 7*11500 = 80500, remaining cost = 74200 -> unrealized +6300
	val := EvaluatePosition(pos, 11500)
	if val.AvailableQuantity != 3 || val.MarketValueMinor != 80500 || val.UnrealizedPnLMinor != 6300 {
		t.Fatalf("unexpected valuation: %+v", val)
	}

	summary := ComputeAccountSummary(CashBalance{
		AccountID:      "acct-1",
		UserID:         "user-1",
		Currency:       money.INR,
		AvailableMinor: 500000,
		ReservedMinor:  100000,
		TotalMinor:     600000,
	}, []PositionValuation{val})
	if summary.HoldingsMarketMinor != 80500 || summary.TotalEquityMinor != 680500 || summary.OpenPositionsCount != 1 {
		t.Fatalf("unexpected account summary: %+v", summary)
	}

	// Liquidate remaining 7 shares @ 100.00 INR (10000): proceeds 70000 - cost 74200 = -4200 -> net realized = 0
	pos, realized2, err := ApplySellFill(pos, 7, 10000)
	if err != nil {
		t.Fatalf("final sell failed: %v", err)
	}
	if realized2 != -4200 || pos.TotalQuantity != 0 || pos.TotalCostMinor != 0 || pos.RealizedPnLMinor != 0 {
		t.Fatalf("unexpected closed position state: pos=%+v realized2=%d", pos, realized2)
	}
	closedVal := EvaluatePosition(pos, 12000)
	if closedVal.MarketValueMinor != 0 || closedVal.UnrealizedPnLMinor != 0 {
		t.Fatalf("closed position should have zero market/unrealized values: %+v", closedVal)
	}
}

func TestApplySellFillLargeCostBasisNoOverflow(t *testing.T) {
	pos := Position{
		AccountID:      "acct-big",
		UserID:         "user-big",
		InstrumentID:   "NSE-SIM:RELIANCE",
		TotalQuantity:  10_000,
		TotalCostMinor: 5_000_000_000_000_000, // 5e15 * 5000 = 2.5e19 > MaxInt64
		AvgCostMinor:   500_000_000_000,
	}
	next, realized, err := ApplySellFill(pos, 5_000, 600_000_000_000)
	if err != nil {
		t.Fatalf("ApplySellFill large cost basis failed: %v", err)
	}
	// proceeds = 5000 * 600e9 = 3e15; costRemoved = 5e15 * 5000 / 10000 = 2.5e15 -> realized = +5e14
	if next.TotalCostMinor != 2_500_000_000_000_000 || realized != 500_000_000_000_000 {
		t.Fatalf("unexpected big cost basis relief: totalCost=%d realized=%d", next.TotalCostMinor, realized)
	}
}

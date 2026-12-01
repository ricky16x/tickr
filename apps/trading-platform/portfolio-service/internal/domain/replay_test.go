package domain

import "testing"

type fill struct {
	buy   bool
	qty   int64
	price int64
}

func permutations(in []fill) [][]fill {
	if len(in) <= 1 {
		return [][]fill{append([]fill(nil), in...)}
	}
	var out [][]fill
	for i := range in {
		rest := append(append([]fill(nil), in[:i]...), in[i+1:]...)
		for _, p := range permutations(rest) {
			out = append(out, append([]fill{in[i]}, p...))
		}
	}
	return out
}

// settleWithRetry mimics the settlement worker: a fill that cannot apply yet (e.g. a SELL that arrives
// before the BUY that funds it) is left PENDING and retried until no progress is possible.
func settleWithRetry(fills []fill) (Position, int64, []fill) {
	pos := Position{AccountID: "a", UserID: "u", InstrumentID: "NSE-SIM:X", ExchangeID: "NSE-SIM", Symbol: "X", Currency: "INR"}
	pending := append([]fill(nil), fills...)
	var realized int64
	for progress := true; progress && len(pending) > 0; {
		progress = false
		var still []fill
		for _, f := range pending {
			var err error
			if f.buy {
				var next Position
				if next, err = ApplyBuyFill(pos, f.qty, f.price); err == nil {
					pos = next
				}
			} else {
				var next Position
				var r int64
				pos.ReservedQuantity = f.qty // SELL orders reserve shares before they can fill
				if next, r, err = ApplySellFill(pos, f.qty, f.price); err == nil {
					pos, realized = next, realized+r
				} else {
					pos.ReservedQuantity = 0
				}
			}
			if err != nil {
				still = append(still, f)
			} else {
				progress = true
			}
		}
		pending = still
	}
	return pos, realized, pending
}

// Out-of-order delivery: whatever order fills arrive in, once the retry loop drains, share count and the
// cost-basis conservation law must hold, and a SELL that arrives first must be rejected without corrupting state.
func TestOutOfOrderFillsConvergeAndConserveCostBasis(t *testing.T) {
	fills := []fill{{true, 4, 10000}, {true, 6, 11000}, {false, 3, 12000}, {false, 5, 9000}}
	const buysCost, proceeds = int64(4*10000 + 6*11000), int64(3*12000 + 5*9000)

	for _, order := range permutations(fills) {
		pos, realized, pending := settleWithRetry(order)
		if len(pending) != 0 {
			t.Fatalf("order %v left %d fills unsettled", order, len(pending))
		}
		if pos.TotalQuantity != 2 {
			t.Fatalf("order %v: quantity %d, want 2", order, pos.TotalQuantity)
		}
		if pos.RealizedPnLMinor != realized {
			t.Fatalf("order %v: position realized %d != accumulated %d", order, pos.RealizedPnLMinor, realized)
		}
		// remaining cost + cost removed by sells == total bought, where cost removed = proceeds - realized
		if got := pos.TotalCostMinor + (proceeds - realized); got != buysCost {
			t.Fatalf("order %v: cost basis not conserved: %d != %d (pos=%+v realized=%d)", order, got, buysCost, pos, realized)
		}
	}
}

func TestSellBeforeBuyIsRejectedAndLeavesPositionUntouched(t *testing.T) {
	pos := Position{AccountID: "a", UserID: "u", InstrumentID: "NSE-SIM:X", Currency: "INR", ReservedQuantity: 5}
	before := pos
	if _, _, err := ApplySellFill(pos, 5, 10000); err == nil {
		t.Fatal("selling shares that were never bought must fail")
	}
	if pos != before {
		t.Fatalf("failed sell mutated the position: %+v", pos)
	}
}

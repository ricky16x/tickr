// Package risk implements isolated pre-trade validation and buying-power / securities
// checks within order-service using clean repository interfaces so it can be extracted independently.
package risk

import (
	"context"
	"fmt"
	"math/bits"
	"strings"

	"tickr/apps/trading-platform/order-service/internal/domain"
	apperrors "tickr/pkg/errors"
	"tickr/pkg/money"
)

// AccountInfo summarizes authoritative trading account ownership and eligibility.
type AccountInfo struct {
	ID       string
	UserID   string
	Currency string
	Status   string
}

// InstrumentSpec summarizes market instrument metadata and trading status.
type InstrumentSpec struct {
	ID            string
	ExchangeID    string
	Symbol        string
	Currency      string
	TickSizeMinor int64
	LotSize       int64
	BasePriceMinor int64
	TradingStatus string
}

// AccountReader looks up user-owned trading accounts in tickr_trading.
type AccountReader interface {
	FindTradingAccount(ctx context.Context, userID, accountID, currency string) (AccountInfo, error)
}

// MarketReader queries MarketDataService for instrument rules, market session state, and reference price.
type MarketReader interface {
	GetInstrumentAndSession(ctx context.Context, exchangeID, symbol string) (spec InstrumentSpec, sessionState string, err error)
	GetReferencePrice(ctx context.Context, exchangeID, symbol string) (lastPriceMinor int64, bestAskMinor int64, bestBidMinor int64, err error)
}

// BuyingPowerReader queries authoritative LedgerService available balances (never Redis).
type BuyingPowerReader interface {
	GetAvailableCashMinor(ctx context.Context, accountID, userID string, currency money.Currency) (int64, error)
}

// SecuritiesReader checks authoritative securities holdings minus active reservations for SELL orders.
type SecuritiesReader interface {
	GetAvailableShares(ctx context.Context, accountID, instrumentID string) (totalQty int64, reservedQty int64, err error)
}

// Policy configures quantitative risk bounds and BUY safety margins.
type Policy struct {
	MaxOrderQuantity       int64
	MaxOrderNotionalMinor  int64
	MarketSlippageBPS      int64
	MaxLimitDeviationBPS   int64
	AllowPreOpenSimulation bool
}

// DefaultPolicy provides sensible local-trading risk defaults.
func DefaultPolicy() Policy {
	return Policy{
		MaxOrderQuantity:      100000,
		MaxOrderNotionalMinor: 500000000, // 5,000,000.00 INR or USD
		MarketSlippageBPS:     500,       // 5% buffer for MARKET / STOP_MARKET BUY orders
		MaxLimitDeviationBPS:  0,         // Allow deep dip/premium limit orders (override per policy if needed)
	}
}

// Assessment returns the approved reservation specification produced by CheckOrder.
type Assessment struct {
	Account               AccountInfo
	Instrument            InstrumentSpec
	ReferencePriceMinor   int64
	RequiredCashMinor     int64
	RequiredQuantity      int64
}

// Checker isolates pre-trade risk evaluation behind an interface for future service extraction.
type Checker interface {
	CheckOrder(ctx context.Context, in domain.SubmitInput) (Assessment, error)
}

// Engine implements Checker against authoritative account, market, ledger, and position readers.
type Engine struct {
	policy   Policy
	accounts AccountReader
	market   MarketReader
	ledger   BuyingPowerReader
	sec      SecuritiesReader
}

// NewEngine constructs a risk Engine.
func NewEngine(
	policy Policy,
	accounts AccountReader,
	market MarketReader,
	ledger BuyingPowerReader,
	sec SecuritiesReader,
) *Engine {
	if policy.MaxOrderQuantity <= 0 {
		policy = DefaultPolicy()
	}
	return &Engine{
		policy:   policy,
		accounts: accounts,
		market:   market,
		ledger:   ledger,
		sec:      sec,
	}
}

// CheckOrder validates parameter invariants, ownership, session state, price ticks,
// notional limits, and buying power (BUY) or available holdings (SELL).
func (e *Engine) CheckOrder(ctx context.Context, raw domain.SubmitInput) (Assessment, error) {
	in := raw.Normalize()
	if err := in.ValidateParams(e.policy.MaxOrderQuantity); err != nil {
		return Assessment{}, err
	}

	spec, sessState, err := e.market.GetInstrumentAndSession(ctx, in.ExchangeID, in.Symbol)
	if err != nil {
		return Assessment{}, err
	}
	if !strings.EqualFold(spec.TradingStatus, "ACTIVE") {
		return Assessment{}, apperrors.New(apperrors.CodeConflict, fmt.Sprintf("instrument %s is not ACTIVE (%s)", spec.ID, spec.TradingStatus))
	}
	if !e.policy.AllowPreOpenSimulation && !strings.EqualFold(sessState, "OPEN") {
		return Assessment{}, apperrors.New(apperrors.CodeConflict, fmt.Sprintf("market %s session is %s; orders require OPEN session", in.ExchangeID, sessState))
	}

	if spec.LotSize > 1 && in.Quantity%spec.LotSize != 0 {
		return Assessment{}, apperrors.New(apperrors.CodeInvalidArgument, fmt.Sprintf("quantity %d must be a multiple of lot_size %d", in.Quantity, spec.LotSize))
	}
	if spec.TickSizeMinor > 1 {
		if in.LimitPriceMinor > 0 && in.LimitPriceMinor%spec.TickSizeMinor != 0 {
			return Assessment{}, apperrors.New(apperrors.CodeInvalidArgument, fmt.Sprintf("limit_price %d is not aligned to tick_size %d", in.LimitPriceMinor, spec.TickSizeMinor))
		}
		if in.StopPriceMinor > 0 && in.StopPriceMinor%spec.TickSizeMinor != 0 {
			return Assessment{}, apperrors.New(apperrors.CodeInvalidArgument, fmt.Sprintf("stop_price %d is not aligned to tick_size %d", in.StopPriceMinor, spec.TickSizeMinor))
		}
	}

	acct, err := e.accounts.FindTradingAccount(ctx, in.UserID, in.AccountID, spec.Currency)
	if err != nil {
		return Assessment{}, err
	}
	if acct.UserID != in.UserID {
		return Assessment{}, apperrors.New(apperrors.CodeForbidden, "account ownership mismatch")
	}
	if !strings.EqualFold(acct.Status, "ACTIVE") {
		return Assessment{}, apperrors.New(apperrors.CodeForbidden, fmt.Sprintf("trading account %s is %s", acct.ID, acct.Status))
	}
	if !strings.EqualFold(acct.Currency, spec.Currency) {
		return Assessment{}, apperrors.New(apperrors.CodeInvalidArgument, fmt.Sprintf("account currency %s does not match instrument currency %s", acct.Currency, spec.Currency))
	}

	lastPx, bestAsk, _, err := e.market.GetReferencePrice(ctx, in.ExchangeID, in.Symbol)
	if err != nil {
		return Assessment{}, err
	}
	refPx := lastPx
	if refPx <= 0 {
		refPx = spec.BasePriceMinor
	}
	if in.Side == domain.SideBuy && bestAsk > 0 {
		refPx = max(refPx, bestAsk)
	}

	if e.policy.MaxLimitDeviationBPS > 0 && refPx > 0 && in.LimitPriceMinor > 0 {
		diff := in.LimitPriceMinor - refPx
		if diff < 0 {
			diff = -diff
		}
		hiL, loL := bits.Mul64(uint64(diff), 10000)
		hiR, loR := bits.Mul64(uint64(refPx), uint64(e.policy.MaxLimitDeviationBPS))
		if hiL > hiR || (hiL == hiR && loL > loR) {
			return Assessment{}, apperrors.New(apperrors.CodeInvalidArgument, "limit_price exceeds maximum allowed deviation from market reference price")
		}
	}

	cur := money.Currency(spec.Currency)
	out := Assessment{
		Account:             acct,
		Instrument:          spec,
		ReferencePriceMinor: refPx,
	}

	if in.Side == domain.SideBuy {
		reqCash, err := domain.RequiredBuyReservation(
			in.OrderType,
			in.Quantity,
			in.LimitPriceMinor,
			in.StopPriceMinor,
			refPx,
			e.policy.MarketSlippageBPS,
			cur,
		)
		if err != nil {
			return Assessment{}, err
		}
		if e.policy.MaxOrderNotionalMinor > 0 && reqCash.MinorUnits > e.policy.MaxOrderNotionalMinor {
			return Assessment{}, apperrors.New(apperrors.CodeInvalidArgument, "order notional exceeds risk policy limit")
		}
		availMinor, err := e.ledger.GetAvailableCashMinor(ctx, acct.ID, in.UserID, cur)
		if err != nil {
			return Assessment{}, err
		}
		if availMinor < reqCash.MinorUnits {
			return Assessment{}, apperrors.New(apperrors.CodeConflict, fmt.Sprintf("insufficient buying power: need %s available %s",
				reqCash.String(), (money.Money{MinorUnits: availMinor, Currency: cur}).String()))
		}
		out.RequiredCashMinor = reqCash.MinorUnits
		return out, nil
	}

	// SELL order checks authoritative holdings minus existing reservations.
	if e.policy.MaxOrderNotionalMinor > 0 {
		estUnit := refPx
		if in.LimitPriceMinor > 0 {
			estUnit = in.LimitPriceMinor
		}
		if estUnit > 0 {
			if m, err := money.New(estUnit, cur); err == nil {
				estNotional, mulErr := m.MulQuantity(in.Quantity)
				if mulErr != nil {
					return Assessment{}, apperrors.New(apperrors.CodeInvalidArgument, "sell notional overflows 64-bit bounds")
				}
				if estNotional.MinorUnits > e.policy.MaxOrderNotionalMinor {
					return Assessment{}, apperrors.New(apperrors.CodeInvalidArgument, "sell notional exceeds risk policy limit")
				}
			}
		}
	}

	totalQty, reservedQty, err := e.sec.GetAvailableShares(ctx, acct.ID, spec.ID)
	if err != nil {
		return Assessment{}, err
	}
	availShares := totalQty - reservedQty
	if availShares < in.Quantity {
		return Assessment{}, apperrors.New(apperrors.CodeConflict, fmt.Sprintf("insufficient securities available to sell: need %d available %d", in.Quantity, availShares))
	}
	out.RequiredQuantity = in.Quantity
	return out, nil
}

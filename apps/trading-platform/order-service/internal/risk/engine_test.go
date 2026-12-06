package risk_test

import (
	"context"
	"testing"

	"tickr/apps/trading-platform/order-service/internal/domain"
	"tickr/apps/trading-platform/order-service/internal/risk"
	apperrors "tickr/pkg/errors"
	"tickr/pkg/money"
)

type stubAccountReader struct{ acct risk.AccountInfo }

func (s stubAccountReader) FindTradingAccount(_ context.Context, userID, _, _ string) (risk.AccountInfo, error) {
	if s.acct.ID == "" {
		return risk.AccountInfo{}, apperrors.New(apperrors.CodeNotFound, "account not found")
	}
	if s.acct.UserID == "" {
		s.acct.UserID = userID
	}
	return s.acct, nil
}

type stubMarketReader struct {
	spec    risk.InstrumentSpec
	session string
	lastPx  int64
}

func (m stubMarketReader) GetInstrumentAndSession(_ context.Context, _, _ string) (risk.InstrumentSpec, string, error) {
	return m.spec, m.session, nil
}

func (m stubMarketReader) GetReferencePrice(_ context.Context, _, _ string) (int64, int64, int64, error) {
	return m.lastPx, m.lastPx + 5, m.lastPx - 5, nil
}

type stubLedger struct{ avail int64 }

func (l stubLedger) GetAvailableCashMinor(_ context.Context, _, _ string, _ money.Currency) (int64, error) {
	return l.avail, nil
}

type stubSec struct{ total, reserved int64 }

func (s stubSec) GetAvailableShares(_ context.Context, _, _ string) (int64, int64, error) {
	return s.total, s.reserved, nil
}

func TestRiskEngineChecks(t *testing.T) {
	baseSpec := risk.InstrumentSpec{
		ID: "NSE-SIM:RELIANCE", ExchangeID: "NSE-SIM", Symbol: "RELIANCE",
		Currency: "INR", TickSizeMinor: 5, LotSize: 1, BasePriceMinor: 294500, TradingStatus: "ACTIVE",
	}
	baseAcct := risk.AccountInfo{ID: "acct-1", UserID: "u1", Currency: "INR", Status: "ACTIVE"}

	// 1. Valid BUY order passes with exact cash reservation
	eng := risk.NewEngine(risk.DefaultPolicy(), stubAccountReader{baseAcct}, stubMarketReader{baseSpec, "OPEN", 294500}, stubLedger{5000000}, stubSec{10, 0})
	assess, err := eng.CheckOrder(context.Background(), domain.SubmitInput{
		UserID: "u1", AccountID: "acct-1", ExchangeID: "NSE-SIM", Symbol: "RELIANCE",
		Side: "BUY", OrderType: "LIMIT", Quantity: 10, LimitPriceMinor: 295000, IdempotencyKey: "k1",
	})
	if err != nil || assess.RequiredCashMinor != 2950000 {
		t.Fatalf("expected valid BUY risk pass=2950000, got %+v err=%v", assess, err)
	}

	// 2. Closed market session rejected
	closedEng := risk.NewEngine(risk.DefaultPolicy(), stubAccountReader{baseAcct}, stubMarketReader{baseSpec, "CLOSED", 294500}, stubLedger{5000000}, stubSec{10, 0})
	if _, err := closedEng.CheckOrder(context.Background(), domain.SubmitInput{
		UserID: "u1", ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Side: "BUY", OrderType: "MARKET", Quantity: 1, IdempotencyKey: "k2",
	}); err == nil {
		t.Fatal("expected CLOSED market session rejection")
	}

	// 3. Tick size misalignment rejected
	if _, err := eng.CheckOrder(context.Background(), domain.SubmitInput{
		UserID: "u1", ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Side: "BUY", OrderType: "LIMIT", Quantity: 1, LimitPriceMinor: 295002, IdempotencyKey: "k3",
	}); err == nil {
		t.Fatal("expected tick-size misalignment rejection")
	}

	// 4. Insufficient buying power rejected
	poorEng := risk.NewEngine(risk.DefaultPolicy(), stubAccountReader{baseAcct}, stubMarketReader{baseSpec, "OPEN", 294500}, stubLedger{100000}, stubSec{0, 0})
	if _, err := poorEng.CheckOrder(context.Background(), domain.SubmitInput{
		UserID: "u1", ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Side: "BUY", OrderType: "LIMIT", Quantity: 5, LimitPriceMinor: 295000, IdempotencyKey: "k4",
	}); err == nil {
		t.Fatal("expected insufficient buying power rejection")
	}

	// 5. Insufficient securities accounting for active reservations rejected
	sellEng := risk.NewEngine(risk.DefaultPolicy(), stubAccountReader{baseAcct}, stubMarketReader{baseSpec, "OPEN", 294500}, stubLedger{5000000}, stubSec{10, 7})
	if _, err := sellEng.CheckOrder(context.Background(), domain.SubmitInput{
		UserID: "u1", ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Side: "SELL", OrderType: "LIMIT", Quantity: 4, LimitPriceMinor: 295000, IdempotencyKey: "k5",
	}); err == nil {
		t.Fatal("expected insufficient unreserved shares (10-7=3 < 4) rejection")
	}

	// 6. Account ownership mismatch rejected
	wrongOwner := risk.NewEngine(risk.DefaultPolicy(), stubAccountReader{risk.AccountInfo{ID: "acct-2", UserID: "victim", Currency: "INR", Status: "ACTIVE"}}, stubMarketReader{baseSpec, "OPEN", 294500}, stubLedger{5000000}, stubSec{10, 0})
	if _, err := wrongOwner.CheckOrder(context.Background(), domain.SubmitInput{
		UserID: "attacker", AccountID: "acct-2", ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Side: "BUY", OrderType: "LIMIT", Quantity: 1, LimitPriceMinor: 295000, IdempotencyKey: "k6",
	}); err == nil {
		t.Fatal("expected forbidden ownership error")
	}

	// 7. Deep discount BUY LIMIT (e.g. 1100 when market is 1750) is allowed under DefaultPolicy
	deepDipSpec := baseSpec
	deepDipSpec.BasePriceMinor = 175000
	deepEng := risk.NewEngine(risk.DefaultPolicy(), stubAccountReader{baseAcct}, stubMarketReader{deepDipSpec, "OPEN", 175000}, stubLedger{5000000}, stubSec{100, 0})
	if _, err := deepEng.CheckOrder(context.Background(), domain.SubmitInput{
		UserID: "u1", AccountID: "acct-1", ExchangeID: "NSE-SIM", Symbol: "RELIANCE",
		Side: "BUY", OrderType: "LIMIT", Quantity: 5, LimitPriceMinor: 110000, IdempotencyKey: "k-deep",
	}); err != nil {
		t.Fatalf("expected deep discount BUY LIMIT 1100 at 1750 market to be accepted, got err=%v", err)
	}

	// 8. Huge limit price cannot overflow diff*10000 price-band arithmetic when deviation band is enabled
	smallRefSpec := baseSpec
	smallRefSpec.TickSizeMinor = 1
	bandPolicy := risk.DefaultPolicy()
	bandPolicy.MaxLimitDeviationBPS = 5000
	bandEng := risk.NewEngine(bandPolicy, stubAccountReader{baseAcct}, stubMarketReader{smallRefSpec, "OPEN", 1}, stubLedger{5000000}, stubSec{100, 0})
	if _, err := bandEng.CheckOrder(context.Background(), domain.SubmitInput{
		UserID: "u1", AccountID: "acct-1", ExchangeID: "NSE-SIM", Symbol: "RELIANCE",
		Side: "SELL", OrderType: "LIMIT", Quantity: 1, LimitPriceMinor: 1_000_000_000_000_000, IdempotencyKey: "k7",
	}); err == nil {
		t.Fatal("expected huge limit price to be rejected by overflow-safe price-band check")
	}

	// 9. SELL notional multiplication overflow is rejected instead of skipped
	bigHoldEng := risk.NewEngine(risk.DefaultPolicy(), stubAccountReader{baseAcct}, stubMarketReader{smallRefSpec, "OPEN", 1_000_000_000_00}, stubLedger{5000000}, stubSec{200_000_000, 0})
	if _, err := bigHoldEng.CheckOrder(context.Background(), domain.SubmitInput{
		UserID: "u1", AccountID: "acct-1", ExchangeID: "NSE-SIM", Symbol: "RELIANCE",
		Side: "SELL", OrderType: "LIMIT", Quantity: 100_000_000, LimitPriceMinor: 1_000_000_000_00, IdempotencyKey: "k8",
	}); err == nil {
		t.Fatal("expected SELL notional overflow to be rejected")
	}
}

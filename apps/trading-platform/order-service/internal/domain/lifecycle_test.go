package domain_test

import (
	"testing"

	"tickr/apps/trading-platform/order-service/internal/domain"
	"tickr/pkg/money"
)

func TestOrderLifecycleTransitionsAndValidation(t *testing.T) {
	if !domain.CanTransition(domain.StatusPendingValidation, domain.StatusAccepted) {
		t.Fatal("expected PENDING_VALIDATION -> ACCEPTED allowed")
	}
	if !domain.CanTransition(domain.StatusOpen, domain.StatusPartiallyFilled) ||
		!domain.CanTransition(domain.StatusPartiallyFilled, domain.StatusFilled) {
		t.Fatal("expected OPEN -> PARTIALLY_FILLED -> FILLED allowed")
	}
	if !domain.CanTransition(domain.StatusPendingCancel, domain.StatusOpen) ||
		!domain.CanTransition(domain.StatusPendingCancel, domain.StatusExpired) {
		t.Fatal("expected PENDING_CANCEL -> OPEN and PENDING_CANCEL -> EXPIRED allowed")
	}
	if domain.CanTransition(domain.StatusFilled, domain.StatusCancelled) {
		t.Fatal("FILLEd -> CANCELLED must be rejected")
	}
	if domain.CanTransition(domain.StatusCancelled, domain.StatusOpen) {
		t.Fatal("CANCELLED -> OPEN must be rejected")
	}

	validLimit := domain.SubmitInput{
		UserID: "u1", ExchangeID: "nse-sim", Symbol: "reliance", Side: "buy",
		OrderType: "limit", Quantity: 10, LimitPriceMinor: 295000, IdempotencyKey: "k1",
	}.Normalize()
	if err := validLimit.ValidateParams(10000); err != nil {
		t.Fatalf("unexpected validation error: %v", err)
	}

	excessiveLimit := domain.SubmitInput{
		UserID: "u1", ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Side: "BUY",
		OrderType: "LIMIT", Quantity: 1, LimitPriceMinor: domain.MaxOrderPriceMinor + 1, IdempotencyKey: "k-maxpx",
	}
	if err := excessiveLimit.ValidateParams(10000); err == nil {
		t.Fatal("expected excessive limit_price above MaxOrderPriceMinor to fail validation")
	}

	invalidMarketWithPrice := domain.SubmitInput{
		UserID: "u1", ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Side: "BUY",
		OrderType: "MARKET", Quantity: 10, LimitPriceMinor: 295000, IdempotencyKey: "k2",
	}
	if err := invalidMarketWithPrice.ValidateParams(10000); err == nil {
		t.Fatal("expected MARKET order with limit_price to fail validation")
	}

	invalidStopIOC := domain.SubmitInput{
		UserID: "u1", ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Side: "BUY",
		OrderType: "STOP_MARKET", TimeInForce: "IOC", Quantity: 5, StopPriceMinor: 299000, IdempotencyKey: "k3",
	}
	if err := invalidStopIOC.ValidateParams(10000); err == nil {
		t.Fatal("expected STOP_MARKET + IOC to be rejected")
	}
}

func TestBuyingPowerReservationMath(t *testing.T) {
	// LIMIT buy uses exact limit_price * quantity
	limRes, err := domain.RequiredBuyReservation(domain.OrderTypeLimit, 10, 295000, 0, 294500, 500, money.INR)
	if err != nil || limRes.MinorUnits != 2950000 {
		t.Fatalf("expected exact 2950000, got %+v err=%v", limRes, err)
	}

	// MARKET buy adds 500 bps (5%) safety buffer rounded up over reference price
	mktRes, err := domain.RequiredBuyReservation(domain.OrderTypeMarket, 10, 0, 0, 200000, 500, money.INR)
	if err != nil || mktRes.MinorUnits != 2100000 {
		t.Fatalf("expected 2100000 (200000*1.05*10), got %+v err=%v", mktRes, err)
	}
}

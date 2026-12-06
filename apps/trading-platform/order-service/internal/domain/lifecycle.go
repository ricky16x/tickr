// Package domain defines canonical order types, lifecycle state transitions, parameter validation,
// request fingerprinting, and fixed-point buying-power calculation for order-service.
package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	apperrors "tickr/pkg/errors"
	"tickr/pkg/money"
)

const (
	SideBuy  = "BUY"
	SideSell = "SELL"

	OrderTypeMarket     = "MARKET"
	OrderTypeLimit      = "LIMIT"
	OrderTypeStopMarket = "STOP_MARKET"
	OrderTypeStopLimit  = "STOP_LIMIT"

	TIFDay = "DAY"
	TIFGTC = "GTC"
	TIFIOC = "IOC"

	StatusPendingValidation = "PENDING_VALIDATION"
	StatusAccepted          = "ACCEPTED"
	StatusOpen              = "OPEN"
	StatusPartiallyFilled   = "PARTIALLY_FILLED"
	StatusFilled            = "FILLED"
	StatusPendingCancel     = "PENDING_CANCEL"
	StatusCancelled         = "CANCELLED"
	StatusRejected          = "REJECTED"
	StatusExpired           = "EXPIRED"
)

var validTransitions = map[string]map[string]bool{
	StatusPendingValidation: {
		StatusAccepted: true,
		StatusRejected: true,
	},
	StatusAccepted: {
		StatusOpen:            true,
		StatusPartiallyFilled: true,
		StatusFilled:          true,
		StatusCancelled:       true,
		StatusRejected:        true,
		StatusExpired:         true,
	},
	StatusOpen: {
		StatusPartiallyFilled: true,
		StatusFilled:          true,
		StatusPendingCancel:   true,
		StatusCancelled:       true,
		StatusExpired:         true,
	},
	StatusPartiallyFilled: {
		StatusPartiallyFilled: true,
		StatusFilled:          true,
		StatusPendingCancel:   true,
		StatusCancelled:       true,
		StatusExpired:         true,
	},
	StatusPendingCancel: {
		StatusOpen:            true,
		StatusCancelled:       true,
		StatusExpired:         true,
		StatusFilled:          true,
		StatusPartiallyFilled: true,
	},
}

// IsTerminal reports whether status represents an irreversible end state.
func IsTerminal(status string) bool {
	switch status {
	case StatusFilled, StatusCancelled, StatusRejected, StatusExpired:
		return true
	default:
		return false
	}
}

// CanTransition verifies whether from -> to is permitted in the order state machine.
func CanTransition(from, to string) bool {
	targets, ok := validTransitions[from]
	if !ok {
		return false
	}
	return targets[to]
}

// Order represents a persisted trading order record in tickr_trading.
type Order struct {
	ID                      string     `json:"id"`
	UserID                  string     `json:"user_id"`
	AccountID               string     `json:"account_id"`
	ExchangeID              string     `json:"exchange_id"`
	Symbol                  string     `json:"symbol"`
	InstrumentID            string     `json:"instrument_id"`
	Side                    string     `json:"side"`
	OrderType               string     `json:"order_type"`
	TimeInForce             string     `json:"time_in_force"`
	Currency                string     `json:"currency"`
	Quantity                int64      `json:"quantity"`
	FilledQuantity          int64      `json:"filled_quantity"`
	RemainingQuantity       int64      `json:"remaining_quantity"`
	LimitPriceMinor         *int64     `json:"limit_price_minor,omitempty"`
	StopPriceMinor          *int64     `json:"stop_price_minor,omitempty"`
	AvgFillPriceMinor       int64      `json:"avg_fill_price_minor"`
	CumulativeNotionalMinor int64      `json:"cumulative_notional_minor"`
	Status                  string     `json:"status"`
	RejectionReason         string     `json:"rejection_reason,omitempty"`
	ReservationID           string     `json:"reservation_id,omitempty"`
	ReservedAmountMinor     int64      `json:"reserved_amount_minor"`
	IdempotencyKey          string     `json:"idempotency_key"`
	CorrelationID           string     `json:"correlation_id"`
	ExpiresAt               *time.Time `json:"expires_at,omitempty"`
	CreatedAt               time.Time  `json:"created_at"`
	UpdatedAt               time.Time  `json:"updated_at"`
}

// OrderEvent represents one immutable state transition record in order_events.
type OrderEvent struct {
	ID            string         `json:"id"`
	OrderID       string         `json:"order_id"`
	EventSequence int64          `json:"event_sequence"`
	FromStatus    string         `json:"from_status"`
	ToStatus      string         `json:"to_status"`
	Reason        string         `json:"reason,omitempty"`
	Actor         string         `json:"actor"`
	Metadata      map[string]any `json:"metadata,omitempty"`
	CreatedAt     time.Time      `json:"created_at"`
}

// SubmitInput captures normalized parameters for an order submission request.
type SubmitInput struct {
	UserID          string     `json:"user_id"`
	AccountID       string     `json:"account_id"`
	ExchangeID      string     `json:"exchange_id"`
	Symbol          string     `json:"symbol"`
	Side            string     `json:"side"`
	OrderType       string     `json:"order_type"`
	TimeInForce     string     `json:"time_in_force"`
	Quantity        int64      `json:"quantity"`
	LimitPriceMinor int64      `json:"limit_price_minor"`
	StopPriceMinor  int64      `json:"stop_price_minor"`
	IdempotencyKey  string     `json:"idempotency_key"`
	CorrelationID   string     `json:"correlation_id"`
	ExpiresAt       *time.Time `json:"expires_at,omitempty"`
}

// Normalize uppercases canonical enum/symbol fields and defaults TimeInForce to DAY.
func (s SubmitInput) Normalize() SubmitInput {
	s.ExchangeID = strings.ToUpper(strings.TrimSpace(s.ExchangeID))
	s.Symbol = strings.ToUpper(strings.TrimSpace(s.Symbol))
	s.Side = strings.ToUpper(strings.TrimSpace(s.Side))
	s.OrderType = strings.ToUpper(strings.TrimSpace(s.OrderType))
	s.TimeInForce = strings.ToUpper(strings.TrimSpace(s.TimeInForce))
	if s.TimeInForce == "" {
		s.TimeInForce = TIFDay
	}
	return s
}

// InstrumentID returns the canonical EXCHANGE:SYMBOL identifier.
func (s SubmitInput) InstrumentID() string {
	return s.ExchangeID + ":" + s.Symbol
}

// MaxOrderPriceMinor bounds per-unit prices at 10^11 minor units (1 billion currency units)
// so integer risk multiplications stay well within signed 64-bit bounds.
const MaxOrderPriceMinor int64 = 1_000_000_000_00

// ValidateParams verifies order parameters before external lookups.
func (s SubmitInput) ValidateParams(maxQty int64) error {
	if strings.TrimSpace(s.UserID) == "" {
		return apperrors.New(apperrors.CodeUnauthorized, "authenticated user_id is required")
	}
	if strings.TrimSpace(s.IdempotencyKey) == "" {
		return apperrors.New(apperrors.CodeInvalidArgument, "idempotency_key is required")
	}
	if s.ExchangeID == "" || s.Symbol == "" {
		return apperrors.New(apperrors.CodeInvalidArgument, "exchange_id and symbol are required")
	}
	if s.Side != SideBuy && s.Side != SideSell {
		return apperrors.New(apperrors.CodeInvalidArgument, "side must be BUY or SELL")
	}
	if s.Quantity <= 0 {
		return apperrors.New(apperrors.CodeInvalidArgument, "quantity must be greater than zero")
	}
	if maxQty > 0 && s.Quantity > maxQty {
		return apperrors.New(apperrors.CodeInvalidArgument, fmt.Sprintf("quantity %d exceeds maximum order limit %d", s.Quantity, maxQty))
	}
	if s.TimeInForce != TIFDay && s.TimeInForce != TIFGTC && s.TimeInForce != TIFIOC {
		return apperrors.New(apperrors.CodeInvalidArgument, "time_in_force must be DAY, GTC, or IOC")
	}
	if s.ExpiresAt != nil && !s.ExpiresAt.IsZero() && !s.ExpiresAt.After(time.Now().UTC()) {
		return apperrors.New(apperrors.CodeInvalidArgument, "expires_at must be in the future")
	}

	switch s.OrderType {
	case OrderTypeMarket:
		if s.LimitPriceMinor != 0 || s.StopPriceMinor != 0 {
			return apperrors.New(apperrors.CodeInvalidArgument, "MARKET order must not specify limit_price or stop_price")
		}
	case OrderTypeLimit:
		if s.LimitPriceMinor <= 0 || s.StopPriceMinor != 0 {
			return apperrors.New(apperrors.CodeInvalidArgument, "LIMIT order requires positive limit_price and no stop_price")
		}
		if s.LimitPriceMinor > MaxOrderPriceMinor {
			return apperrors.New(apperrors.CodeInvalidArgument, fmt.Sprintf("limit_price exceeds maximum allowed price %d", MaxOrderPriceMinor))
		}
	case OrderTypeStopMarket:
		if s.StopPriceMinor <= 0 || s.LimitPriceMinor != 0 {
			return apperrors.New(apperrors.CodeInvalidArgument, "STOP_MARKET order requires positive stop_price and no limit_price")
		}
		if s.StopPriceMinor > MaxOrderPriceMinor {
			return apperrors.New(apperrors.CodeInvalidArgument, fmt.Sprintf("stop_price exceeds maximum allowed price %d", MaxOrderPriceMinor))
		}
		if s.TimeInForce == TIFIOC {
			return apperrors.New(apperrors.CodeInvalidArgument, "STOP_MARKET order cannot use IOC time_in_force")
		}
	case OrderTypeStopLimit:
		if s.StopPriceMinor <= 0 || s.LimitPriceMinor <= 0 {
			return apperrors.New(apperrors.CodeInvalidArgument, "STOP_LIMIT order requires positive limit_price and stop_price")
		}
		if s.LimitPriceMinor > MaxOrderPriceMinor || s.StopPriceMinor > MaxOrderPriceMinor {
			return apperrors.New(apperrors.CodeInvalidArgument, fmt.Sprintf("limit_price and stop_price cannot exceed %d", MaxOrderPriceMinor))
		}
		if s.TimeInForce == TIFIOC {
			return apperrors.New(apperrors.CodeInvalidArgument, "STOP_LIMIT order cannot use IOC time_in_force")
		}
	default:
		return apperrors.New(apperrors.CodeInvalidArgument, fmt.Sprintf("unsupported order_type %q", s.OrderType))
	}
	return nil
}

// Fingerprint computes a deterministic SHA-256 hash over the immutable request parameters
// to detect idempotency key reuse with altered order arguments.
func (s SubmitInput) Fingerprint() string {
	type canonical struct {
		AccountID       string `json:"account_id"`
		ExchangeID      string `json:"exchange_id"`
		Symbol          string `json:"symbol"`
		Side            string `json:"side"`
		OrderType       string `json:"order_type"`
		TimeInForce     string `json:"time_in_force"`
		Quantity        int64  `json:"quantity"`
		LimitPriceMinor int64  `json:"limit_price_minor"`
		StopPriceMinor  int64  `json:"stop_price_minor"`
		ExpiresUnix     int64  `json:"expires_unix,omitempty"`
	}
	c := canonical{
		AccountID:       strings.TrimSpace(s.AccountID),
		ExchangeID:      s.ExchangeID,
		Symbol:          s.Symbol,
		Side:            s.Side,
		OrderType:       s.OrderType,
		TimeInForce:     s.TimeInForce,
		Quantity:        s.Quantity,
		LimitPriceMinor: s.LimitPriceMinor,
		StopPriceMinor:  s.StopPriceMinor,
	}
	if s.ExpiresAt != nil && !s.ExpiresAt.IsZero() {
		c.ExpiresUnix = s.ExpiresAt.UTC().Unix()
	}
	raw, _ := json.Marshal(c)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// RequiredBuyReservation computes the exact integer minor-unit funds required for a BUY order.
// Policy:
// - LIMIT & STOP_LIMIT: reserve exact LimitPriceMinor * Quantity (limit order never fills above limit).
// - MARKET: apply configurable SlippageBufferBPS (rounded up via integer arithmetic) to refPriceMinor * Quantity.
// - STOP_MARKET: use max(refPriceMinor, StopPriceMinor) * (10000 + SlippageBufferBPS) / 10000 rounded up.
func RequiredBuyReservation(
	orderType string,
	qty, limitPriceMinor, stopPriceMinor, refPriceMinor, slippageBufferBPS int64,
	currency money.Currency,
) (money.Money, error) {
	if qty <= 0 {
		return money.Money{}, apperrors.New(apperrors.CodeInvalidArgument, "quantity must be positive")
	}
	if slippageBufferBPS < 0 {
		slippageBufferBPS = 0
	}

	var unitPriceMinor int64
	switch orderType {
	case OrderTypeLimit, OrderTypeStopLimit:
		unitPriceMinor = limitPriceMinor
	case OrderTypeMarket:
		if refPriceMinor <= 0 {
			return money.Money{}, apperrors.New(apperrors.CodeUnavailable, "market reference price unavailable for MARKET order")
		}
		unitPriceMinor = applyBPSCeiling(refPriceMinor, slippageBufferBPS)
	case OrderTypeStopMarket:
		base := max(refPriceMinor, stopPriceMinor)
		if base <= 0 {
			return money.Money{}, apperrors.New(apperrors.CodeInvalidArgument, "stop_price must be positive")
		}
		unitPriceMinor = applyBPSCeiling(base, slippageBufferBPS)
	default:
		return money.Money{}, apperrors.New(apperrors.CodeInvalidArgument, "unsupported order_type")
	}

	if unitPriceMinor <= 0 {
		return money.Money{}, apperrors.New(apperrors.CodeInvalidArgument, "risk price must be positive")
	}
	m, err := money.New(unitPriceMinor, currency)
	if err != nil {
		return money.Money{}, apperrors.New(apperrors.CodeInvalidArgument, err.Error())
	}
	total, err := m.MulQuantity(qty)
	if err != nil {
		return money.Money{}, apperrors.New(apperrors.CodeInvalidArgument, "order notional overflows 64-bit bounds")
	}
	return total, nil
}

func applyBPSCeiling(priceMinor, bufferBPS int64) int64 {
	if bufferBPS <= 0 {
		return priceMinor
	}
	if priceMinor > math.MaxInt64/(10000+bufferBPS) {
		return math.MaxInt64
	}
	num := priceMinor*(10000+bufferBPS) + 9999
	return num / 10000
}

// ReleaseTask represents a durable reservation release/expiry pending acknowledgment
// for a rejected, cancelled, expired, or filled order.
type ReleaseTask struct {
	OrderID            string
	UserID             string
	AccountID          string
	Side               string
	Currency           string
	ReservationID      string
	CorrelationID      string
	ReleaseAmountMinor int64
	Expire             bool
	IdempotencyKey     string
}

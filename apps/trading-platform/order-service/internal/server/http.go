// Package server exposes authenticated REST endpoints and internal gRPC handlers for order-service.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"tickr/apps/trading-platform/order-service/internal/domain"
	"tickr/apps/trading-platform/order-service/internal/service"
	"tickr/apps/trading-platform/order-service/internal/store"
	pkgauth "tickr/pkg/auth"
	apperrors "tickr/pkg/errors"
	"tickr/pkg/health"
	"tickr/pkg/logger"
	"tickr/pkg/metrics"
	"tickr/pkg/money"
)

// Config wires HTTP router dependencies for order-service.
type Config struct {
	Coordinator *service.Coordinator
	Tokens      *pkgauth.TokenManager
	Logger      *slog.Logger
	Probe       *health.Probe
	Metrics     *metrics.Registry
}

type httpServer struct {
	cfg Config
}

// NewHTTPHandler constructs the order-service REST API router enforcing JWT authentication and user isolation.
func NewHTTPHandler(cfg Config) http.Handler {
	s := &httpServer{cfg: cfg}
	mux := http.NewServeMux()
	if cfg.Probe != nil {
		mux.Handle("GET /healthz", cfg.Probe.Handler())
		mux.Handle("GET /readyz", cfg.Probe.Handler())
	}
	if cfg.Metrics != nil {
		mux.Handle("GET /metrics", cfg.Metrics.Handler())
	}

	mux.HandleFunc("POST /api/v1/orders", s.requireAuth(s.handleSubmitOrder))
	mux.HandleFunc("GET /api/v1/orders", s.requireAuth(s.handleListOrders))
	mux.HandleFunc("GET /api/v1/orders/{id}", s.requireAuth(s.handleGetOrder))
	mux.HandleFunc("DELETE /api/v1/orders/{id}", s.requireAuth(s.handleCancelOrder))

	return withRequestID(mux)
}

type submitOrderHTTPRequest struct {
	IdempotencyKey  string     `json:"idempotency_key"`
	AccountID       string     `json:"account_id"`
	ExchangeID      string     `json:"exchange_id"`
	Symbol          string     `json:"symbol"`
	Side            string     `json:"side"`
	OrderType       string     `json:"order_type"`
	TimeInForce     string     `json:"time_in_force"`
	Quantity        int64      `json:"quantity"`
	LimitPrice      string     `json:"limit_price"`
	StopPrice       string     `json:"stop_price"`
	LimitPriceMinor int64      `json:"limit_price_minor"`
	StopPriceMinor  int64      `json:"stop_price_minor"`
	ExpiresAt       *time.Time `json:"expires_at,omitempty"`
}

// OrderDTO formats monetary values strictly as exact decimal strings alongside integer minor units.
type OrderDTO struct {
	OrderID             string              `json:"order_id"`
	UserID              string              `json:"user_id"`
	AccountID           string              `json:"account_id"`
	ExchangeID          string              `json:"exchange_id"`
	Symbol              string              `json:"symbol"`
	InstrumentID        string              `json:"instrument_id"`
	Side                string              `json:"side"`
	OrderType           string              `json:"order_type"`
	TimeInForce         string              `json:"time_in_force"`
	Currency            string              `json:"currency"`
	Quantity            int64               `json:"quantity"`
	FilledQuantity      int64               `json:"filled_quantity"`
	RemainingQuantity   int64               `json:"remaining_quantity"`
	LimitPrice          string              `json:"limit_price,omitempty"`
	StopPrice           string              `json:"stop_price,omitempty"`
	LimitPriceMinor     *int64              `json:"limit_price_minor,omitempty"`
	StopPriceMinor      *int64              `json:"stop_price_minor,omitempty"`
	AvgFillPrice        string              `json:"avg_fill_price"`
	AvgFillPriceMinor   int64               `json:"avg_fill_price_minor"`
	Status              string              `json:"status"`
	RejectionReason     string              `json:"rejection_reason,omitempty"`
	ReservationID       string              `json:"reservation_id,omitempty"`
	ReservedAmount      string              `json:"reserved_amount"`
	ReservedAmountMinor int64               `json:"reserved_amount_minor"`
	IdempotencyKey      string              `json:"idempotency_key"`
	CorrelationID       string              `json:"correlation_id"`
	ExpiresAt           *time.Time          `json:"expires_at,omitempty"`
	CreatedAt           time.Time           `json:"created_at"`
	UpdatedAt           time.Time           `json:"updated_at"`
	Events              []domain.OrderEvent `json:"events,omitempty"`
}

func toOrderDTO(o domain.Order, events []domain.OrderEvent) OrderDTO {
	cur := money.Currency(o.Currency)
	dto := OrderDTO{
		OrderID:             o.ID,
		UserID:              o.UserID,
		AccountID:           o.AccountID,
		ExchangeID:          o.ExchangeID,
		Symbol:              o.Symbol,
		InstrumentID:        o.InstrumentID,
		Side:                o.Side,
		OrderType:           o.OrderType,
		TimeInForce:         o.TimeInForce,
		Currency:            o.Currency,
		Quantity:            o.Quantity,
		FilledQuantity:      o.FilledQuantity,
		RemainingQuantity:   o.RemainingQuantity,
		LimitPriceMinor:     o.LimitPriceMinor,
		StopPriceMinor:      o.StopPriceMinor,
		AvgFillPrice:        (money.Money{MinorUnits: o.AvgFillPriceMinor, Currency: cur}).DecimalString(),
		AvgFillPriceMinor:   o.AvgFillPriceMinor,
		Status:              o.Status,
		RejectionReason:     o.RejectionReason,
		ReservationID:       o.ReservationID,
		ReservedAmount:      (money.Money{MinorUnits: o.ReservedAmountMinor, Currency: cur}).DecimalString(),
		ReservedAmountMinor: o.ReservedAmountMinor,
		IdempotencyKey:      o.IdempotencyKey,
		CorrelationID:       o.CorrelationID,
		ExpiresAt:           o.ExpiresAt,
		CreatedAt:           o.CreatedAt,
		UpdatedAt:           o.UpdatedAt,
		Events:              events,
	}
	if o.LimitPriceMinor != nil {
		dto.LimitPrice = (money.Money{MinorUnits: *o.LimitPriceMinor, Currency: cur}).DecimalString()
	}
	if o.StopPriceMinor != nil {
		dto.StopPrice = (money.Money{MinorUnits: *o.StopPriceMinor, Currency: cur}).DecimalString()
	}
	return dto
}

func (s *httpServer) handleSubmitOrder(w http.ResponseWriter, r *http.Request, claims *pkgauth.TokenClaims) {
	var req submitOrderHTTPRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeError(w, apperrors.New(apperrors.CodeInvalidArgument, "invalid JSON payload"))
		return
	}

	idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if idemKey == "" {
		idemKey = strings.TrimSpace(req.IdempotencyKey)
	}
	if idemKey == "" {
		writeError(w, apperrors.New(apperrors.CodeInvalidArgument, "Idempotency-Key header or idempotency_key field is required"))
		return
	}

	cur := money.INR
	if strings.EqualFold(strings.TrimSpace(req.ExchangeID), "US-SIM") {
		cur = money.USD
	}

	limitMinor := req.LimitPriceMinor
	if limitMinor == 0 && strings.TrimSpace(req.LimitPrice) != "" {
		m, err := money.ParseDecimal(req.LimitPrice, cur)
		if err != nil {
			writeError(w, apperrors.New(apperrors.CodeInvalidArgument, "invalid limit_price decimal format"))
			return
		}
		limitMinor = m.MinorUnits
	}
	stopMinor := req.StopPriceMinor
	if stopMinor == 0 && strings.TrimSpace(req.StopPrice) != "" {
		m, err := money.ParseDecimal(req.StopPrice, cur)
		if err != nil {
			writeError(w, apperrors.New(apperrors.CodeInvalidArgument, "invalid stop_price decimal format"))
			return
		}
		stopMinor = m.MinorUnits
	}

	ord, code, rawReplay, err := s.cfg.Coordinator.SubmitOrder(r.Context(), domain.SubmitInput{
		UserID:          claims.UserID,
		AccountID:       req.AccountID,
		ExchangeID:      req.ExchangeID,
		Symbol:          req.Symbol,
		Side:            req.Side,
		OrderType:       req.OrderType,
		TimeInForce:     req.TimeInForce,
		Quantity:        req.Quantity,
		LimitPriceMinor: limitMinor,
		StopPriceMinor:  stopMinor,
		IdempotencyKey:  idemKey,
		CorrelationID:   requestIDFromContext(r.Context()),
		ExpiresAt:       req.ExpiresAt,
	})
	if err != nil {
		if s.cfg.Logger != nil {
			logger.FromContext(r.Context(), s.cfg.Logger).Warn("order submission rejected", "user_id", claims.UserID, "error", err)
		}
		writeError(w, err)
		return
	}

	if len(rawReplay) > 0 {
		var cachedOrd domain.Order
		if uErr := json.Unmarshal(rawReplay, &cachedOrd); uErr == nil {
			writeJSON(w, code, toOrderDTO(cachedOrd, nil))
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(code)
		_, _ = w.Write(rawReplay)
		return
	}

	writeJSON(w, code, toOrderDTO(ord, nil))
}

func (s *httpServer) handleListOrders(w http.ResponseWriter, r *http.Request, claims *pkgauth.TokenClaims) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))

	orders, total, err := s.cfg.Coordinator.ListOrders(r.Context(), store.ListOrdersFilter{
		UserID:     claims.UserID,
		AccountID:  q.Get("account_id"),
		ExchangeID: q.Get("exchange"),
		Symbol:     q.Get("symbol"),
		Status:     q.Get("status"),
		Limit:      limit,
		Offset:     offset,
	})
	if err != nil {
		writeError(w, err)
		return
	}
	items := make([]OrderDTO, 0, len(orders))
	for _, o := range orders {
		items = append(items, toOrderDTO(o, nil))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"orders": items,
		"total":  total,
	})
}

func (s *httpServer) handleGetOrder(w http.ResponseWriter, r *http.Request, claims *pkgauth.TokenClaims) {
	orderID := strings.TrimSpace(r.PathValue("id"))
	if orderID == "" {
		writeError(w, apperrors.New(apperrors.CodeInvalidArgument, "order_id is required"))
		return
	}
	ord, events, err := s.cfg.Coordinator.GetOrder(r.Context(), claims.UserID, orderID)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toOrderDTO(ord, events))
}

func (s *httpServer) handleCancelOrder(w http.ResponseWriter, r *http.Request, claims *pkgauth.TokenClaims) {
	orderID := strings.TrimSpace(r.PathValue("id"))
	if orderID == "" {
		writeError(w, apperrors.New(apperrors.CodeInvalidArgument, "order_id is required"))
		return
	}
	ord, err := s.cfg.Coordinator.CancelOrder(r.Context(), claims.UserID, orderID, requestIDFromContext(r.Context()))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toOrderDTO(ord, nil))
}

type authedHandler func(http.ResponseWriter, *http.Request, *pkgauth.TokenClaims)

func (s *httpServer) requireAuth(next authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		bearer, ok := pkgauth.ExtractBearerToken(r.Header.Get("Authorization"))
		if !ok {
			writeError(w, apperrors.New(apperrors.CodeUnauthorized, "missing bearer token"))
			return
		}
		claims, err := s.cfg.Tokens.VerifyAccessToken(bearer)
		if err != nil {
			writeError(w, apperrors.New(apperrors.CodeUnauthorized, "invalid or expired token"))
			return
		}
		next(w, r, claims)
	}
}

type ctxKey string

const ctxKeyRequestID ctxKey = "request_id"

func withRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := strings.TrimSpace(r.Header.Get("X-Request-ID"))
		if reqID == "" {
			reqID = uuid.NewString()
		}
		w.Header().Set("X-Request-ID", reqID)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKeyRequestID, reqID)))
	})
}

func requestIDFromContext(ctx context.Context) string {
	v, _ := ctx.Value(ctxKeyRequestID).(string)
	return v
}

func decodeJSON(body io.ReadCloser, dst any) error {
	defer body.Close()
	return json.NewDecoder(io.LimitReader(body, 64*1024)).Decode(dst)
}

func writeError(w http.ResponseWriter, err error) {
	status := apperrors.HTTPStatusFromError(err)
	code := apperrors.CodeInternal
	msg := "internal server error"
	if appErr, ok := errors.AsType[*apperrors.AppError](err); ok {
		code = appErr.Code
		msg = appErr.Message
	}
	writeJSON(w, status, map[string]any{
		"error": map[string]string{
			"code":    string(code),
			"message": msg,
		},
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

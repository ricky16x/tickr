// Package server implements the HTTP REST and gRPC transport adapters for portfolio-service.
package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"tickr/apps/trading-platform/portfolio-service/internal/domain"
	"tickr/apps/trading-platform/portfolio-service/internal/service"
	"tickr/apps/trading-platform/portfolio-service/internal/store"
	pkgauth "tickr/pkg/auth"
	apperrors "tickr/pkg/errors"
	"tickr/pkg/health"
	"tickr/pkg/metrics"
	"tickr/pkg/money"
)

// HTTPConfig configures the portfolio-service HTTP server.
type HTTPConfig struct {
	Coordinator *service.Coordinator
	Tokens      *pkgauth.TokenManager
	Probe       *health.Probe
	Metrics     *metrics.Registry
}

// NewHTTPHandler builds the authenticated /api/v1/portfolio/* router.
func NewHTTPHandler(cfg HTTPConfig) http.Handler {
	s := &httpHandler{cfg: cfg}
	mux := http.NewServeMux()
	if cfg.Probe != nil {
		mux.Handle("GET /healthz", cfg.Probe.Handler())
		mux.Handle("GET /readyz", cfg.Probe.Handler())
	}
	if cfg.Metrics != nil {
		mux.Handle("GET /metrics", cfg.Metrics.Handler())
	}

	mux.HandleFunc("GET /api/v1/portfolio/summary", s.requireUser(s.handleSummary))
	mux.HandleFunc("GET /api/v1/portfolio/positions", s.requireUser(s.handlePositions))
	mux.HandleFunc("GET /api/v1/portfolio/trades", s.requireUser(s.handleTrades))
	mux.HandleFunc("GET /api/v1/portfolio/performance", s.requireUser(s.handlePerformance))
	mux.HandleFunc("POST /api/v1/portfolio/snapshots", s.requireUser(s.handleTriggerSnapshot))
	mux.HandleFunc("POST /api/v1/portfolio/reconcile", s.requireUser(s.handleReconcile))

	return withRequestID(mux)
}

type httpHandler struct {
	cfg HTTPConfig
}

func (s *httpHandler) requireUser(next func(http.ResponseWriter, *http.Request, string, []string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if uid := strings.TrimSpace(r.Header.Get("X-Verified-User-ID")); uid != "" {
			next(w, r, uid, []string{"USER"})
			return
		}
		tok, ok := pkgauth.ExtractBearerToken(r.Header.Get("Authorization"))
		if !ok || s.cfg.Tokens == nil {
			writeError(w, apperrors.New(apperrors.CodeUnauthorized, "authentication required"))
			return
		}
		claims, err := s.cfg.Tokens.VerifyAccessToken(tok)
		if err != nil {
			writeError(w, apperrors.New(apperrors.CodeUnauthorized, "invalid or expired token"))
			return
		}
		next(w, r, claims.UserID, claims.Roles)
	}
}

func (s *httpHandler) handleSummary(w http.ResponseWriter, r *http.Request, userID string, _ []string) {
	currency := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("currency")))
	summaries, positions, err := s.cfg.Coordinator.GetSummary(r.Context(), userID, currency)
	if err != nil {
		writeError(w, err)
		return
	}
	openCount := 0
	for _, p := range positions {
		if p.TotalQuantity > 0 {
			openCount++
		}
	}
	outAccounts := make([]map[string]any, 0, len(summaries))
	for _, a := range summaries {
		outAccounts = append(outAccounts, formatSummary(a))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user_id":              userID,
		"accounts":             outAccounts,
		"open_positions_count": openCount,
		"evaluated_at":         time.Now().UTC(),
	})
}

func (s *httpHandler) handlePositions(w http.ResponseWriter, r *http.Request, userID string, _ []string) {
	currency := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("currency")))
	includeZero := r.URL.Query().Get("include_zero") == "true"
	vals, err := s.cfg.Coordinator.ListPositions(r.Context(), userID, currency, includeZero)
	if err != nil {
		writeError(w, err)
		return
	}
	items := make([]map[string]any, 0, len(vals))
	for _, v := range vals {
		items = append(items, formatPosition(v))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user_id":   userID,
		"positions": items,
	})
}

func (s *httpHandler) handleTrades(w http.ResponseWriter, r *http.Request, userID string, _ []string) {
	instID := strings.TrimSpace(r.URL.Query().Get("instrument_id"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	trades, total, err := s.cfg.Coordinator.ListTrades(r.Context(), userID, instID, limit, offset)
	if err != nil {
		writeError(w, err)
		return
	}
	items := make([]map[string]any, 0, len(trades))
	for _, tr := range trades {
		items = append(items, formatTrade(tr))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user_id": userID,
		"trades":  items,
		"total":   total,
	})
}

func (s *httpHandler) handlePerformance(w http.ResponseWriter, r *http.Request, userID string, _ []string) {
	currency := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("currency")))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	snaps, err := s.cfg.Coordinator.GetPerformance(r.Context(), userID, currency, limit)
	if err != nil {
		writeError(w, err)
		return
	}
	items := make([]map[string]any, 0, len(snaps))
	for _, sn := range snaps {
		items = append(items, formatSnapshot(sn))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user_id":   userID,
		"snapshots": items,
	})
}

func (s *httpHandler) handleTriggerSnapshot(w http.ResponseWriter, r *http.Request, userID string, _ []string) {
	created, err := s.cfg.Coordinator.CaptureSnapshots(r.Context(), userID)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"user_id":           userID,
		"snapshots_created": created,
	})
}

func (s *httpHandler) handleReconcile(w http.ResponseWriter, r *http.Request, userID string, roles []string) {
	repair := r.URL.Query().Get("repair") != "false"
	targetUser := userID
	if pkgauth.HasRole(roles, "ADMIN") && strings.EqualFold(r.URL.Query().Get("scope"), "all") {
		targetUser = ""
	}
	rep, err := s.cfg.Coordinator.ReconcilePortfolio(r.Context(), targetUser, repair)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"run_id":            rep.RunID,
		"status":            rep.Status,
		"checked_trades":    rep.CheckedTrades,
		"checked_positions": rep.CheckedPositions,
		"checked_orders":    rep.CheckedOrders,
		"discrepancy_count": rep.DiscrepancyCount,
		"repaired_count":    rep.RepairedCount,
		"details":           rep.Details,
	})
}

func formatSummary(a domain.AccountSummary) map[string]any {
	return map[string]any{
		"account_id":            a.AccountID,
		"currency":              string(a.Currency),
		"cash_available":        (money.Money{MinorUnits: a.CashAvailableMinor, Currency: a.Currency}).DecimalString(),
		"cash_reserved":         (money.Money{MinorUnits: a.CashReservedMinor, Currency: a.Currency}).DecimalString(),
		"cash_total":            (money.Money{MinorUnits: a.CashTotalMinor, Currency: a.Currency}).DecimalString(),
		"holdings_market_value": (money.Money{MinorUnits: a.HoldingsMarketMinor, Currency: a.Currency}).DecimalString(),
		"total_cost_basis":      (money.Money{MinorUnits: a.TotalCostBasisMinor, Currency: a.Currency}).DecimalString(),
		"realized_pnl":          (money.Money{MinorUnits: a.RealizedPnLMinor, Currency: a.Currency}).DecimalString(),
		"unrealized_pnl":        (money.Money{MinorUnits: a.UnrealizedPnLMinor, Currency: a.Currency}).DecimalString(),
		"total_equity":          (money.Money{MinorUnits: a.TotalEquityMinor, Currency: a.Currency}).DecimalString(),
		"cash_available_minor":  a.CashAvailableMinor,
		"cash_reserved_minor":   a.CashReservedMinor,
		"cash_total_minor":      a.CashTotalMinor,
		"holdings_market_minor": a.HoldingsMarketMinor,
		"total_cost_basis_minor": a.TotalCostBasisMinor,
		"realized_pnl_minor":    a.RealizedPnLMinor,
		"unrealized_pnl_minor":  a.UnrealizedPnLMinor,
		"total_equity_minor":    a.TotalEquityMinor,
		"open_positions_count":  a.OpenPositionsCount,
	}
}

func formatPosition(v domain.PositionValuation) map[string]any {
	cur := money.Currency(v.Currency)
	return map[string]any{
		"account_id":          v.AccountID,
		"user_id":             v.UserID,
		"instrument_id":       v.InstrumentID,
		"exchange_id":         v.ExchangeID,
		"symbol":              v.Symbol,
		"currency":            v.Currency,
		"total_quantity":      v.TotalQuantity,
		"reserved_quantity":   v.ReservedQuantity,
		"available_quantity":  v.AvailableQuantity,
		"avg_cost":            (money.Money{MinorUnits: v.AvgCostMinor, Currency: cur}).DecimalString(),
		"total_cost":          (money.Money{MinorUnits: v.TotalCostMinor, Currency: cur}).DecimalString(),
		"market_price":        (money.Money{MinorUnits: v.MarketPriceMinor, Currency: cur}).DecimalString(),
		"market_value":        (money.Money{MinorUnits: v.MarketValueMinor, Currency: cur}).DecimalString(),
		"realized_pnl":        (money.Money{MinorUnits: v.RealizedPnLMinor, Currency: cur}).DecimalString(),
		"unrealized_pnl":      (money.Money{MinorUnits: v.UnrealizedPnLMinor, Currency: cur}).DecimalString(),
		"avg_cost_minor":      v.AvgCostMinor,
		"total_cost_minor":    v.TotalCostMinor,
		"market_price_minor":  v.MarketPriceMinor,
		"market_value_minor":  v.MarketValueMinor,
		"realized_pnl_minor":  v.RealizedPnLMinor,
		"unrealized_pnl_minor": v.UnrealizedPnLMinor,
		"updated_at":          v.UpdatedAt,
	}
}

func formatTrade(t store.TradeView) map[string]any {
	cur := money.Currency(t.Currency)
	return map[string]any{
		"trade_id":              t.TradeID,
		"order_id":              t.OrderID,
		"user_id":               t.UserID,
		"account_id":            t.AccountID,
		"instrument_id":         t.InstrumentID,
		"exchange_id":           t.ExchangeID,
		"symbol":                t.Symbol,
		"currency":              t.Currency,
		"side":                  t.Side,
		"quantity":              t.Quantity,
		"price":                 (money.Money{MinorUnits: t.PriceMinor, Currency: cur}).DecimalString(),
		"notional":              (money.Money{MinorUnits: t.NotionalMinor, Currency: cur}).DecimalString(),
		"realized_pnl":          (money.Money{MinorUnits: t.RealizedPnLMinor, Currency: cur}).DecimalString(),
		"price_minor":           t.PriceMinor,
		"notional_minor":        t.NotionalMinor,
		"realized_pnl_minor":    t.RealizedPnLMinor,
		"counterparty_type":     t.CounterpartyType,
		"liquidity_role":        t.LiquidityRole,
		"settlement_status":     t.SettlementStatus,
		"ledger_transaction_id": t.LedgerTransactionID,
		"executed_at":           t.ExecutedAt,
		"settled_at":            t.SettledAt,
	}
}

func formatSnapshot(sn store.SnapshotRecord) map[string]any {
	return map[string]any{
		"snapshot_id":           sn.ID,
		"account_id":            sn.AccountID,
		"currency":              string(sn.Currency),
		"cash_available":        (money.Money{MinorUnits: sn.CashAvailableMinor, Currency: sn.Currency}).DecimalString(),
		"cash_reserved":         (money.Money{MinorUnits: sn.CashReservedMinor, Currency: sn.Currency}).DecimalString(),
		"cash_total":            (money.Money{MinorUnits: sn.CashTotalMinor, Currency: sn.Currency}).DecimalString(),
		"holdings_market_value": (money.Money{MinorUnits: sn.HoldingsMarketMinor, Currency: sn.Currency}).DecimalString(),
		"total_equity":          (money.Money{MinorUnits: sn.TotalEquityMinor, Currency: sn.Currency}).DecimalString(),
		"realized_pnl":          (money.Money{MinorUnits: sn.RealizedPnLMinor, Currency: sn.Currency}).DecimalString(),
		"unrealized_pnl":        (money.Money{MinorUnits: sn.UnrealizedPnLMinor, Currency: sn.Currency}).DecimalString(),
		"total_equity_minor":    sn.TotalEquityMinor,
		"realized_pnl_minor":    sn.RealizedPnLMinor,
		"unrealized_pnl_minor":  sn.UnrealizedPnLMinor,
		"captured_at":           sn.CapturedAt,
	}
}

func withRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.Header.Get("X-Request-ID"))
		if id == "" {
			id = uuid.NewString()
		}
		w.Header().Set("X-Request-ID", id)
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, err error) {
	status := apperrors.HTTPStatusFromError(err)
	code := "INTERNAL_ERROR"
	var appErr *apperrors.AppError
	if errors.As(err, &appErr) && appErr.Code != "" {
		code = string(appErr.Code)
	}
	writeJSON(w, status, map[string]any{
		"error": map[string]string{
			"code":    code,
			"message": err.Error(),
		},
	})
}

// Package server implements the HTTP routing, JWT authentication middleware,
// reverse proxying, WebSocket gateway entrypoint, and account balance aggregation for api-gateway.
package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"tickr/apps/trading-platform/api-gateway/internal/ws"
	pkgauth "tickr/pkg/auth"
	apperrors "tickr/pkg/errors"
	"tickr/pkg/health"
	"tickr/pkg/metrics"
	"tickr/pkg/money"
	ledgerv1 "tickr/shared/gen/go/ledger/v1"
)

// GatewayConfig wires downstream upstreams and auth configuration for api-gateway.
type GatewayConfig struct {
	MarketDataHTTPURL  string
	UserServiceHTTPURL string
	LedgerClient       ledgerv1.LedgerServiceClient
	Tokens             *pkgauth.TokenManager
	Hub                *ws.Hub
	Probe              *health.Probe
	Metrics            *metrics.Registry
}

type accountBalanceDTO struct {
	TradingAccountID string `json:"trading_account_id"`
	Currency         string `json:"currency"`
	Available        string `json:"available"`
	Reserved         string `json:"reserved"`
	Total            string `json:"total"`
	AvailableMinor   int64  `json:"available_minor"`
	ReservedMinor    int64  `json:"reserved_minor"`
	TotalMinor       int64  `json:"total_minor"`
	Status           string `json:"status"`
}

// NewGatewayHandler constructs the HTTP router enforcing auth and user isolation across Phase 3/4 endpoints.
func NewGatewayHandler(cfg GatewayConfig) http.Handler {
	mux := http.NewServeMux()
	if cfg.Probe != nil {
		mux.Handle("GET /healthz", cfg.Probe.Handler())
		mux.Handle("GET /readyz", cfg.Probe.Handler())
	} else {
		mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		})
	}
	if cfg.Metrics != nil {
		mux.Handle("GET /metrics", cfg.Metrics.Handler())
	}

	mux.HandleFunc("GET /ws/v1/market", func(w http.ResponseWriter, r *http.Request) {
		if cfg.Hub == nil {
			writeGatewayError(w, http.StatusServiceUnavailable, "UNAVAILABLE", "websocket hub unavailable")
			return
		}
		userID := ""
		if tok, hasTok := extractOptionalWSToken(r); hasTok {
			if cfg.Tokens == nil {
				writeGatewayError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication verifier unavailable")
				return
			}
			claims, err := cfg.Tokens.VerifyAccessToken(tok)
			if err != nil {
				writeGatewayError(w, http.StatusUnauthorized, "UNAUTHORIZED", "invalid or expired token")
				return
			}
			userID = claims.UserID
		}
		cfg.Hub.ServeWS(w, r, userID)
	})

	if cfg.MarketDataHTTPURL != "" {
		if target, err := url.Parse(cfg.MarketDataHTTPURL); err == nil {
			proxy := sanitizeReverseProxy(target)
			mux.Handle("/api/v1/market/", proxy)
		}
	}

	var userProxy *httputil.ReverseProxy
	if cfg.UserServiceHTTPURL != "" {
		if target, err := url.Parse(cfg.UserServiceHTTPURL); err == nil {
			userProxy = sanitizeReverseProxy(target)
			mux.Handle("/api/v1/auth/", userProxy)
		}
	}

	mux.HandleFunc("GET /api/v1/users/me", requireJWT(cfg.Tokens, func(w http.ResponseWriter, r *http.Request, claims *pkgauth.TokenClaims) {
		if userProxy == nil {
			writeGatewayError(w, http.StatusServiceUnavailable, "UNAVAILABLE", "user service unavailable")
			return
		}
		r = r.Clone(r.Context())
		r.Header.Set("X-Verified-User-ID", claims.UserID)
		userProxy.ServeHTTP(w, r)
	}))

	mux.HandleFunc("/api/v1/admin/users/", requireJWT(cfg.Tokens, func(w http.ResponseWriter, r *http.Request, claims *pkgauth.TokenClaims) {
		if !pkgauth.HasRole(claims.Roles, "ADMIN") {
			writeGatewayError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions")
			return
		}
		if userProxy == nil {
			writeGatewayError(w, http.StatusServiceUnavailable, "UNAVAILABLE", "user service unavailable")
			return
		}
		userProxy.ServeHTTP(w, r)
	}))

	mux.HandleFunc("GET /api/v1/account/balance", requireJWT(cfg.Tokens, func(w http.ResponseWriter, r *http.Request, claims *pkgauth.TokenClaims) {
		if cfg.LedgerClient == nil {
			writeGatewayError(w, http.StatusServiceUnavailable, "UNAVAILABLE", "ledger service unavailable")
			return
		}
		// Strictly bind queries to the JWT subject; ignore any client-supplied user_id.
		resp, err := cfg.LedgerClient.ListUserBalances(r.Context(), &ledgerv1.ListUserBalancesRequest{
			OwnerUserId: claims.UserID,
		})
		if err != nil {
			status := apperrors.HTTPStatusFromError(err)
			if status == http.StatusInternalServerError {
				status = http.StatusBadGateway
			}
			writeGatewayError(w, status, "LEDGER_ERROR", "failed to fetch account balance")
			return
		}

		currencyFilter := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("currency")))
		balances := make([]accountBalanceDTO, 0, len(resp.GetAccounts()))
		for _, acct := range resp.GetAccounts() {
			if currencyFilter != "" && !strings.EqualFold(acct.GetCurrency(), currencyFilter) {
				continue
			}
			cur := money.Currency(acct.GetCurrency())
			availMinor := acct.GetAvailable().GetMinorUnits()
			resMinor := acct.GetReserved().GetMinorUnits()
			totMinor := acct.GetTotal().GetMinorUnits()

			balances = append(balances, accountBalanceDTO{
				TradingAccountID: acct.GetAccountId(),
				Currency:         acct.GetCurrency(),
				Available:        (money.Money{MinorUnits: availMinor, Currency: cur}).DecimalString(),
				Reserved:         (money.Money{MinorUnits: resMinor, Currency: cur}).DecimalString(),
				Total:            (money.Money{MinorUnits: totMinor, Currency: cur}).DecimalString(),
				AvailableMinor:   availMinor,
				ReservedMinor:    resMinor,
				TotalMinor:       totMinor,
				Status:           acct.GetStatus(),
			})
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"user_id":  claims.UserID,
			"accounts": balances,
		})
	}))

	return withGatewayHeaders(mux)
}

func requireJWT(tokens *pkgauth.TokenManager, next func(http.ResponseWriter, *http.Request, *pkgauth.TokenClaims)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if tokens == nil {
			writeGatewayError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication verifier unavailable")
			return
		}
		tok, ok := pkgauth.ExtractBearerToken(r.Header.Get("Authorization"))
		if !ok {
			writeGatewayError(w, http.StatusUnauthorized, "UNAUTHORIZED", "missing bearer token")
			return
		}
		claims, err := tokens.VerifyAccessToken(tok)
		if err != nil {
			writeGatewayError(w, http.StatusUnauthorized, "UNAUTHORIZED", "invalid or expired token")
			return
		}
		next(w, r, claims)
	}
}

func extractOptionalWSToken(r *http.Request) (string, bool) {
	if tok, ok := pkgauth.ExtractBearerToken(r.Header.Get("Authorization")); ok {
		return tok, true
	}
	if q := strings.TrimSpace(r.URL.Query().Get("token")); q != "" {
		return q, true
	}
	return "", false
}

func sanitizeReverseProxy(target *url.URL) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.SetXForwarded()
			pr.Out.Host = pr.In.Host
			pr.Out.Header.Del("X-User-ID")
			pr.Out.Header.Del("X-Verified-User-ID")
			pr.Out.Header.Del("X-User-Roles")
		},
	}
}

func withGatewayHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := strings.TrimSpace(r.Header.Get("X-Request-ID"))
		if reqID == "" {
			reqID = uuid.NewString()
			r = r.Clone(context.WithValue(r.Context(), struct{}{}, reqID))
			r.Header.Set("X-Request-ID", reqID)
		}
		w.Header().Set("X-Request-ID", reqID)
		next.ServeHTTP(w, r)
	})
}

func writeGatewayError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{
			"code":    code,
			"message": msg,
		},
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

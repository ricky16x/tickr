// Package server implements the HTTP routing, JWT authentication middleware,
// reverse proxying, WebSocket gateway entrypoint, and account balance aggregation for api-gateway.
package server

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"tickr/apps/trading-platform/api-gateway/internal/ws"
	pkgauth "tickr/pkg/auth"
	apperrors "tickr/pkg/errors"
	"tickr/pkg/health"
	"tickr/pkg/metrics"
	"tickr/pkg/money"
	"tickr/pkg/tracing"
	ledgerv1 "tickr/shared/gen/go/ledger/v1"
	matchingv1 "tickr/shared/gen/go/matching/v1"
)

// GatewayConfig wires downstream upstreams and auth configuration for api-gateway.
type GatewayConfig struct {
	MarketDataHTTPURL          string
	UserServiceHTTPURL         string
	OrderServiceHTTPURL        string
	PortfolioServiceHTTPURL    string
	NotificationServiceHTTPURL string
	AnalyticsServiceHTTPURL    string
	LedgerClient               ledgerv1.LedgerServiceClient
	MatchingClient             matchingv1.MatchingServiceClient
	Tokens                     *pkgauth.TokenManager
	Hub                        *ws.Hub
	Probe                      *health.Probe
	Metrics                    *metrics.Registry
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
	tickets := newWSTicketStore(30*time.Second, 10000)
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

	mux.HandleFunc("POST /api/v1/ws/ticket", requireJWT(cfg.Tokens, func(w http.ResponseWriter, r *http.Request, claims *pkgauth.TokenClaims) {
		ticket := tickets.Issue(claims.UserID)
		writeJSON(w, http.StatusOK, map[string]any{
			"ticket":             ticket,
			"expires_in_seconds": 30,
		})
	}))

	mux.HandleFunc("GET /ws/v1/market", func(w http.ResponseWriter, r *http.Request) {
		if cfg.Hub == nil {
			writeGatewayError(w, http.StatusServiceUnavailable, "UNAVAILABLE", "websocket hub unavailable")
			return
		}
		userID, ok, errMsg := resolveOptionalWSUser(r, cfg.Tokens, tickets)
		if !ok {
			writeGatewayError(w, http.StatusUnauthorized, "UNAUTHORIZED", errMsg)
			return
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

	var orderProxy, portfolioProxy, notifProxy, analyticsProxy *httputil.ReverseProxy
	if cfg.OrderServiceHTTPURL != "" {
		if target, err := url.Parse(cfg.OrderServiceHTTPURL); err == nil {
			orderProxy = sanitizeReverseProxy(target)
		}
	}
	if cfg.PortfolioServiceHTTPURL != "" {
		if target, err := url.Parse(cfg.PortfolioServiceHTTPURL); err == nil {
			portfolioProxy = sanitizeReverseProxy(target)
		}
	}
	if cfg.NotificationServiceHTTPURL != "" {
		if target, err := url.Parse(cfg.NotificationServiceHTTPURL); err == nil {
			notifProxy = sanitizeReverseProxy(target)
		}
	}
	if cfg.AnalyticsServiceHTTPURL != "" {
		if target, err := url.Parse(cfg.AnalyticsServiceHTTPURL); err == nil {
			analyticsProxy = sanitizeReverseProxy(target)
		}
	}

	orderLimiter := newUserWindowLimiter(120, 10*time.Second)
	orderHandler := requireJWT(cfg.Tokens, func(w http.ResponseWriter, r *http.Request, claims *pkgauth.TokenClaims) {
		if r.Method == http.MethodPost || r.Method == http.MethodDelete {
			if !orderLimiter.allow(claims.UserID, time.Now().UTC()) {
				writeGatewayError(w, http.StatusTooManyRequests, "RATE_LIMITED", "too many order mutations; retry shortly")
				return
			}
		}
		serveVerifiedProxy(w, r, claims, orderProxy, "order service unavailable")
	})
	mux.HandleFunc("/api/v1/orders", orderHandler)
	mux.HandleFunc("/api/v1/orders/", orderHandler)

	portfolioHandler := verifiedProxyHandler(cfg.Tokens, portfolioProxy, "portfolio service unavailable")
	mux.HandleFunc("/api/v1/portfolio", portfolioHandler)
	mux.HandleFunc("/api/v1/portfolio/", portfolioHandler)

	notifHandler := verifiedProxyHandler(cfg.Tokens, notifProxy, "notification service unavailable")
	mux.HandleFunc("/api/v1/notifications", notifHandler)
	mux.HandleFunc("/api/v1/notifications/", notifHandler)

	analyticsHandler := verifiedProxyHandler(cfg.Tokens, analyticsProxy, "analytics service unavailable")
	mux.HandleFunc("/api/v1/analytics", analyticsHandler)
	mux.HandleFunc("/api/v1/analytics/", analyticsHandler)

	privateWSHandler := requireAuthenticatedWS(cfg.Tokens, tickets, cfg.Hub)
	mux.HandleFunc("GET /ws/v1/orders", privateWSHandler)
	mux.HandleFunc("GET /ws/v1/portfolio", privateWSHandler)

	mux.HandleFunc("GET /api/v1/matching/book/{exchange}/{symbol}", func(w http.ResponseWriter, r *http.Request) {
		if cfg.MatchingClient == nil {
			writeGatewayError(w, http.StatusServiceUnavailable, "UNAVAILABLE", "matching engine unavailable")
			return
		}
		depth, _ := strconv.Atoi(r.URL.Query().Get("depth"))
		if depth <= 0 {
			depth = 20
		} else if depth > 500 {
			depth = 500
		}
		resp, err := cfg.MatchingClient.GetBookSnapshot(r.Context(), &matchingv1.GetBookSnapshotRequest{
			ExchangeId: r.PathValue("exchange"),
			Symbol:     r.PathValue("symbol"),
			Depth:      int32(depth),
		})
		if err != nil {
			writeGatewayError(w, apperrors.HTTPStatusFromError(err), "MATCHING_ERROR", "failed to fetch matching book snapshot")
			return
		}
		type lvlDTO struct {
			Price             string `json:"price"`
			PriceMinor        int64  `json:"price_minor"`
			UserQuantity      int64  `json:"user_quantity"`
			SyntheticQuantity int64  `json:"synthetic_quantity"`
			TotalQuantity     int64  `json:"total_quantity"`
			OrderCount        int32  `json:"order_count"`
		}
		convert := func(in []*matchingv1.BookDepthLevel) []lvlDTO {
			out := make([]lvlDTO, 0, len(in))
			for _, l := range in {
				cur := money.Currency(l.GetPrice().GetCurrency())
				out = append(out, lvlDTO{
					Price:             (money.Money{MinorUnits: l.GetPrice().GetMinorUnits(), Currency: cur}).DecimalString(),
					PriceMinor:        l.GetPrice().GetMinorUnits(),
					UserQuantity:      l.GetUserQuantity(),
					SyntheticQuantity: l.GetSyntheticQuantity(),
					TotalQuantity:     l.GetTotalQuantity(),
					OrderCount:        l.GetOrderCount(),
				})
			}
			return out
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"instrument_id": resp.GetInstrumentId(),
			"last_sequence": resp.GetLastSequence(),
			"bids":          convert(resp.GetBids()),
			"asks":          convert(resp.GetAsks()),
		})
	})

	mux.HandleFunc("GET /api/v1/users/me", requireJWT(cfg.Tokens, func(w http.ResponseWriter, r *http.Request, claims *pkgauth.TokenClaims) {
		if userProxy == nil {
			writeGatewayError(w, http.StatusServiceUnavailable, "UNAVAILABLE", "user service unavailable")
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), verifiedUserIDCtxKey{}, claims.UserID))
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

func serveVerifiedProxy(w http.ResponseWriter, r *http.Request, claims *pkgauth.TokenClaims, proxy *httputil.ReverseProxy, unavailMsg string) {
	if proxy == nil {
		writeGatewayError(w, http.StatusServiceUnavailable, "UNAVAILABLE", unavailMsg)
		return
	}
	r = r.WithContext(context.WithValue(r.Context(), verifiedUserIDCtxKey{}, claims.UserID))
	proxy.ServeHTTP(w, r)
}

func verifiedProxyHandler(tokens *pkgauth.TokenManager, proxy *httputil.ReverseProxy, unavailMsg string) http.HandlerFunc {
	return requireJWT(tokens, func(w http.ResponseWriter, r *http.Request, claims *pkgauth.TokenClaims) {
		serveVerifiedProxy(w, r, claims, proxy, unavailMsg)
	})
}

func requireAuthenticatedWS(tokens *pkgauth.TokenManager, tickets *wsTicketStore, hub *ws.Hub) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if hub == nil {
			writeGatewayError(w, http.StatusServiceUnavailable, "UNAVAILABLE", "websocket hub unavailable")
			return
		}
		userID, ok, errMsg := resolveOptionalWSUser(r, tokens, tickets)
		if !ok || userID == "" {
			if errMsg == "" {
				errMsg = "authentication required"
			}
			writeGatewayError(w, http.StatusUnauthorized, "UNAUTHORIZED", errMsg)
			return
		}
		hub.ServeWS(w, r, userID)
	}
}

func resolveOptionalWSUser(r *http.Request, tokens *pkgauth.TokenManager, tickets *wsTicketStore) (string, bool, string) {
	if strings.TrimSpace(r.URL.Query().Get("token")) != "" {
		return "", false, "query string JWT authentication is disabled; use Authorization header or /api/v1/ws/ticket"
	}
	if ticket := strings.TrimSpace(r.URL.Query().Get("ticket")); ticket != "" {
		uid, ok := tickets.Consume(ticket)
		if !ok {
			return "", false, "invalid or expired websocket ticket"
		}
		return uid, true, ""
	}
	tok, hasTok := extractHeaderWSToken(r)
	if !hasTok {
		return "", true, ""
	}
	if tokens == nil {
		return "", false, "authentication verifier unavailable"
	}
	claims, err := tokens.VerifyAccessToken(tok)
	if err != nil {
		return "", false, "invalid or expired token"
	}
	return claims.UserID, true, ""
}

func extractHeaderWSToken(r *http.Request) (string, bool) {
	if tok, ok := pkgauth.ExtractBearerToken(r.Header.Get("Authorization")); ok {
		return tok, true
	}
	for _, proto := range strings.Split(r.Header.Get("Sec-WebSocket-Protocol"), ",") {
		p := strings.TrimSpace(proto)
		if strings.HasPrefix(p, "bearer.") && len(p) > len("bearer.") {
			return strings.TrimPrefix(p, "bearer."), true
		}
	}
	return "", false
}

type userWindowEntry struct {
	count   int
	resetAt time.Time
}

type userWindowLimiter struct {
	mu      sync.Mutex
	max     int
	window  time.Duration
	entries map[string]userWindowEntry
}

func newUserWindowLimiter(max int, window time.Duration) *userWindowLimiter {
	return &userWindowLimiter{max: max, window: window, entries: make(map[string]userWindowEntry)}
}

func (l *userWindowLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.entries) >= 4096 {
		for k, entry := range l.entries {
			if now.After(entry.resetAt) {
				delete(l.entries, k)
			}
		}
		if _, exists := l.entries[key]; !exists && len(l.entries) >= 16384 {
			return false
		}
	}
	e, ok := l.entries[key]
	if !ok || now.After(e.resetAt) {
		e = userWindowEntry{resetAt: now.Add(l.window)}
	}
	if e.count >= l.max {
		l.entries[key] = e
		return false
	}
	e.count++
	l.entries[key] = e
	return true
}

type wsTicketEntry struct {
	userID    string
	expiresAt time.Time
}

const defaultMaxWSTicketsPerUser = 8

type wsTicketStore struct {
	mu         sync.Mutex
	ttl        time.Duration
	maxSize    int
	maxPerUser int
	entries    map[string]wsTicketEntry
	order      []string
	perUser    map[string][]string
}

func newWSTicketStore(ttl time.Duration, maxSize int) *wsTicketStore {
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	if maxSize <= 0 {
		maxSize = 10000
	}
	return &wsTicketStore{
		ttl:        ttl,
		maxSize:    maxSize,
		maxPerUser: defaultMaxWSTicketsPerUser,
		entries:    make(map[string]wsTicketEntry),
		perUser:    make(map[string][]string),
	}
}

func (s *wsTicketStore) deleteTicketLocked(tok string) {
	entry, ok := s.entries[tok]
	if !ok {
		return
	}
	delete(s.entries, tok)
	if q := s.perUser[entry.userID]; len(q) > 0 {
		kept := q[:0]
		for _, id := range q {
			if id != tok {
				kept = append(kept, id)
			}
		}
		if len(kept) == 0 {
			delete(s.perUser, entry.userID)
		} else {
			s.perUser[entry.userID] = kept
		}
	}
}

func (s *wsTicketStore) Issue(userID string) string {
	now := time.Now().UTC()
	tok := uuid.NewString()
	s.mu.Lock()
	defer s.mu.Unlock()

	if q := s.perUser[userID]; len(q) > 0 {
		for len(q) > 0 {
			head := q[0]
			e, exists := s.entries[head]
			if !exists {
				q = q[1:]
				continue
			}
			if now.After(e.expiresAt) || len(q) >= s.maxPerUser {
				delete(s.entries, head)
				q = q[1:]
				continue
			}
			break
		}
		if len(q) == 0 {
			delete(s.perUser, userID)
		} else {
			s.perUser[userID] = q
		}
	}

	if len(s.entries) >= s.maxSize {
		for k, v := range s.entries {
			if now.After(v.expiresAt) {
				s.deleteTicketLocked(k)
			}
		}
		for len(s.entries) >= s.maxSize && len(s.order) > 0 {
			oldest := s.order[0]
			s.order = s.order[1:]
			s.deleteTicketLocked(oldest)
		}
	} else if len(s.order) > s.maxSize*2 {
		// Periodically compact consumed/expired entries from the global FIFO slice.
		compacted := s.order[:0]
		for _, id := range s.order {
			if _, ok := s.entries[id]; ok {
				compacted = append(compacted, id)
			}
		}
		s.order = compacted
	}

	s.entries[tok] = wsTicketEntry{userID: userID, expiresAt: now.Add(s.ttl)}
	s.order = append(s.order, tok)
	s.perUser[userID] = append(s.perUser[userID], tok)
	return tok
}

func (s *wsTicketStore) Consume(ticket string) (string, bool) {
	now := time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[ticket]
	if !ok {
		return "", false
	}
	s.deleteTicketLocked(ticket)
	if now.After(entry.expiresAt) {
		return "", false
	}
	return entry.userID, true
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

type verifiedUserIDCtxKey struct{}

type requestIDCtxKey struct{}

func sanitizeReverseProxy(target *url.URL) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Transport: &http.Transport{
			DialContext: (&net.Dialer{
				Timeout:   5 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			ResponseHeaderTimeout: 15 * time.Second,
			IdleConnTimeout:       60 * time.Second,
			MaxIdleConnsPerHost:   64,
		},
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.SetXForwarded()
			pr.Out.Host = pr.In.Host
			pr.Out.Header.Del("X-User-ID")
			pr.Out.Header.Del("X-Verified-User-ID")
			pr.Out.Header.Del("X-User-Roles")
			if uid, ok := pr.In.Context().Value(verifiedUserIDCtxKey{}).(string); ok && uid != "" {
				pr.Out.Header.Set("X-Verified-User-ID", uid)
			}
			tracing.InjectHTTPHeaders(pr.In.Context(), pr.Out.Header)
		},
	}
}

func withGatewayHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil && !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		}
		reqID := sanitizeRequestID(r.Header.Get("X-Request-ID"))
		if reqID == "" {
			reqID = uuid.NewString()
		}
		r = r.Clone(context.WithValue(r.Context(), requestIDCtxKey{}, reqID))
		r.Header.Set("X-Request-ID", reqID)
		w.Header().Set("X-Request-ID", reqID)
		next.ServeHTTP(w, r)
	})
}

func sanitizeRequestID(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 128 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.') {
			return ""
		}
	}
	return s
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

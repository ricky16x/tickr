// Package server implements the HTTP REST API and internal gRPC server for user-service.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"
	"tickr/apps/trading-platform/user-service/internal/auth"
	"tickr/apps/trading-platform/user-service/internal/store"
	pkgauth "tickr/pkg/auth"
	apperrors "tickr/pkg/errors"
	"tickr/pkg/health"
	"tickr/pkg/logger"
	"tickr/pkg/metrics"
	"tickr/pkg/money"
	commonv1 "tickr/shared/gen/go/common/v1"
	ledgerv1 "tickr/shared/gen/go/ledger/v1"
	"google.golang.org/grpc/metadata"
)

// UserStore defines authoritative persistence operations needed by HTTP and gRPC handlers.
type UserStore interface {
	RegisterUser(ctx context.Context, email, displayName, password string) (store.UserRecord, error)
	AuthenticateUser(ctx context.Context, email, password string) (store.UserRecord, error)
	StoreRefreshToken(ctx context.Context, userID, tokenHash string, expiresAt time.Time, userAgent, ipAddr string) error
	RotateRefreshToken(ctx context.Context, oldTokenHash, newTokenHash string, newExpiresAt time.Time, userAgent, ipAddr string) (store.UserRecord, error)
	RevokeRefreshToken(ctx context.Context, tokenHash, expectedUserID string) error
	RevokeAllUserTokens(ctx context.Context, userID string) error
	GetUserProfile(ctx context.Context, userID string) (store.UserRecord, error)
}

// AccountProvisioner initializes simulated ledger cash accounts for newly registered users.
type AccountProvisioner interface {
	ProvisionInitialAccounts(ctx context.Context, user store.UserRecord, correlationID string) error
}

// GRPCLedgerProvisioner provisions INR and USD accounts via ledger-service gRPC.
type GRPCLedgerProvisioner struct {
	Client           ledgerv1.LedgerServiceClient
	InitialINRMinor  int64
	InitialUSDMinor  int64
}

// ProvisionInitialAccounts creates idempotent initial cash accounts in ledger-service.
func (p *GRPCLedgerProvisioner) ProvisionInitialAccounts(ctx context.Context, user store.UserRecord, correlationID string) error {
	if p == nil || p.Client == nil {
		return nil
	}
	if strings.TrimSpace(correlationID) != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, "x-correlation-id", correlationID)
	}
	for _, acct := range user.TradingAccounts {
		initialMinor := int64(0)
		switch money.Currency(acct.Currency) {
		case money.INR:
			initialMinor = p.InitialINRMinor
		case money.USD:
			initialMinor = p.InitialUSDMinor
		}
		_, err := p.Client.CreateAccount(ctx, &ledgerv1.CreateAccountRequest{
			IdempotencyKey:   "user-init:" + acct.ID,
			UserId:           user.ID,
			TradingAccountId: acct.ID,
			Currency:         acct.Currency,
			InitialFunding: &commonv1.Money{
				Currency:   acct.Currency,
				MinorUnits: initialMinor,
				Scale:      2,
			},
			CorrelationId: correlationID,
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// Config configures the HTTP handlers for user-service.
type Config struct {
	Store           UserStore
	Tokens          *pkgauth.TokenManager
	Limiter         *auth.RateLimiter
	Provisioner     AccountProvisioner
	RefreshTTL      time.Duration
	LoginRateLimit  int64
	LoginRateWindow time.Duration
	Logger          *slog.Logger
	Probe           *health.Probe
	Metrics         *metrics.Registry
}

type httpServer struct {
	cfg Config
}

// NewHTTPHandler constructs the user-service REST router with auth rate limiting and RBAC guards.
func NewHTTPHandler(cfg Config) http.Handler {
	if cfg.RefreshTTL <= 0 {
		cfg.RefreshTTL = 7 * 24 * time.Hour
	}
	if cfg.LoginRateLimit <= 0 {
		cfg.LoginRateLimit = 20
	}
	if cfg.LoginRateWindow <= 0 {
		cfg.LoginRateWindow = time.Minute
	}
	if cfg.Limiter == nil {
		cfg.Limiter = auth.NewRateLimiter(nil)
	}
	s := &httpServer{cfg: cfg}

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

	mux.HandleFunc("POST /api/v1/auth/register", s.handleRegister)
	mux.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/v1/auth/refresh", s.handleRefresh)
	mux.HandleFunc("POST /api/v1/auth/logout", s.handleLogout)
	mux.HandleFunc("GET /api/v1/users/me", s.requireAuth(s.handleGetMe))
	mux.HandleFunc("GET /api/v1/admin/users/{id}", s.requireRole("ADMIN", s.handleAdminGetUser))

	return withRequestID(mux)
}

type registerRequest struct {
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Password    string `json:"password"`
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type refreshRequest struct {
	RefreshToken string `json:"refresh_token"`
}

type logoutRequest struct {
	RefreshToken string `json:"refresh_token"`
	AllSessions  bool   `json:"all_sessions"`
}

type authResponse struct {
	AccessToken  string           `json:"access_token"`
	RefreshToken string           `json:"refresh_token"`
	TokenType    string           `json:"token_type"`
	ExpiresAt    time.Time        `json:"expires_at"`
	User         store.UserRecord `json:"user"`
}

func (s *httpServer) handleRegister(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !s.cfg.Limiter.Allow(r.Context(), "register:ip:"+ip, s.cfg.LoginRateLimit, s.cfg.LoginRateWindow) {
		s.writeError(w, r, apperrors.New(apperrors.CodeRateLimited, "too many registration attempts"))
		return
	}

	var req registerRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		s.writeError(w, r, apperrors.New(apperrors.CodeInvalidArgument, "invalid JSON payload"))
		return
	}

	user, err := s.cfg.Store.RegisterUser(r.Context(), req.Email, req.DisplayName, req.Password)
	if err != nil {
		s.writeError(w, r, err)
		return
	}

	corrID := requestIDFromContext(r.Context())
	if s.cfg.Provisioner != nil {
		if err := s.cfg.Provisioner.ProvisionInitialAccounts(r.Context(), user, corrID); err != nil {
			if s.cfg.Logger != nil {
				logger.FromContext(r.Context(), s.cfg.Logger).Warn("initial ledger account provisioning failed during register; retrying asynchronously (login also heals idempotently)", "user_id", user.ID, "error", err)
			}
			provCtx := context.WithoutCancel(r.Context())
			go func() {
				retryCtx, cancel := context.WithTimeout(provCtx, 10*time.Second)
				defer cancel()
				if rErr := s.cfg.Provisioner.ProvisionInitialAccounts(retryCtx, user, corrID); rErr != nil && s.cfg.Logger != nil {
					logger.FromContext(provCtx, s.cfg.Logger).Warn("async ledger account provisioning retry failed", "user_id", user.ID, "error", rErr)
				}
			}()
		}
	}

	resp, err := s.issueSession(r.Context(), user, r.UserAgent(), ip)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *httpServer) handleLogin(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	var req loginRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		s.writeError(w, r, apperrors.New(apperrors.CodeInvalidArgument, "invalid JSON payload"))
		return
	}

	normEmail := strings.ToLower(strings.TrimSpace(req.Email))
	if !s.cfg.Limiter.Allow(r.Context(), "login:ip:"+ip, s.cfg.LoginRateLimit, s.cfg.LoginRateWindow) ||
		(normEmail != "" && !s.cfg.Limiter.Allow(r.Context(), "login:email_ip:"+normEmail+":"+ip, s.cfg.LoginRateLimit, s.cfg.LoginRateWindow)) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": map[string]string{
				"code":    "RATE_LIMITED",
				"message": "too many login attempts; please retry later",
			},
		})
		return
	}

	user, err := s.cfg.Store.AuthenticateUser(r.Context(), req.Email, req.Password)
	if err != nil {
		s.writeError(w, r, err)
		return
	}

	if s.cfg.Provisioner != nil {
		if pErr := s.cfg.Provisioner.ProvisionInitialAccounts(r.Context(), user, requestIDFromContext(r.Context())); pErr != nil && s.cfg.Logger != nil {
			logger.FromContext(r.Context(), s.cfg.Logger).Warn("idempotent ledger account check on login failed", "user_id", user.ID, "error", pErr)
		}
	}

	resp, err := s.issueSession(r.Context(), user, r.UserAgent(), ip)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *httpServer) handleRefresh(w http.ResponseWriter, r *http.Request) {
	var req refreshRequest
	if err := decodeJSON(r.Body, &req); err != nil || strings.TrimSpace(req.RefreshToken) == "" {
		s.writeError(w, r, apperrors.New(apperrors.CodeInvalidArgument, "refresh_token is required"))
		return
	}

	ip := clientIP(r)
	if !s.cfg.Limiter.Allow(r.Context(), "refresh:ip:"+ip, s.cfg.LoginRateLimit*2, s.cfg.LoginRateWindow) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": map[string]string{
				"code":    "RATE_LIMITED",
				"message": "too many token refresh attempts",
			},
		})
		return
	}

	oldHash := auth.HashRefreshToken(req.RefreshToken)
	newRaw, newHash, err := auth.GenerateRefreshToken()
	if err != nil {
		s.writeError(w, r, apperrors.Wrap(apperrors.CodeInternal, "generate refresh token", err))
		return
	}

	user, err := s.cfg.Store.RotateRefreshToken(
		r.Context(),
		oldHash,
		newHash,
		time.Now().UTC().Add(s.cfg.RefreshTTL),
		r.UserAgent(),
		ip,
	)
	if err != nil {
		s.writeError(w, r, err)
		return
	}

	accessTok, exp, err := s.cfg.Tokens.IssueAccessToken(user.ID, user.Email, user.Roles)
	if err != nil {
		s.writeError(w, r, apperrors.Wrap(apperrors.CodeInternal, "issue access token", err))
		return
	}

	writeJSON(w, http.StatusOK, authResponse{
		AccessToken:  accessTok,
		RefreshToken: newRaw,
		TokenType:    "Bearer",
		ExpiresAt:    exp,
		User:         user,
	})
}

func (s *httpServer) handleLogout(w http.ResponseWriter, r *http.Request) {
	var req logoutRequest
	if err := decodeJSON(r.Body, &req); err != nil && !errors.Is(err, io.EOF) {
		s.writeError(w, r, apperrors.New(apperrors.CodeInvalidArgument, "invalid JSON payload"))
		return
	}

	var authedUserID string
	if bearer, ok := pkgauth.ExtractBearerToken(r.Header.Get("Authorization")); ok {
		if claims, err := s.cfg.Tokens.VerifyAccessToken(bearer); err == nil {
			authedUserID = claims.UserID
		}
	}

	if req.AllSessions {
		if authedUserID == "" {
			s.writeError(w, r, apperrors.New(apperrors.CodeUnauthorized, "authentication required to revoke all sessions"))
			return
		}
		if err := s.cfg.Store.RevokeAllUserTokens(r.Context(), authedUserID); err != nil {
			s.writeError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "logged_out"})
		return
	}

	if strings.TrimSpace(req.RefreshToken) == "" {
		s.writeError(w, r, apperrors.New(apperrors.CodeInvalidArgument, "refresh_token is required"))
		return
	}
	if err := s.cfg.Store.RevokeRefreshToken(r.Context(), auth.HashRefreshToken(req.RefreshToken), authedUserID); err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "logged_out"})
}

func (s *httpServer) handleGetMe(w http.ResponseWriter, r *http.Request, claims *pkgauth.TokenClaims) {
	rec, err := s.cfg.Store.GetUserProfile(r.Context(), claims.UserID)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *httpServer) handleAdminGetUser(w http.ResponseWriter, r *http.Request, _ *pkgauth.TokenClaims) {
	targetID := strings.TrimSpace(r.PathValue("id"))
	rec, err := s.cfg.Store.GetUserProfile(r.Context(), targetID)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *httpServer) issueSession(ctx context.Context, user store.UserRecord, userAgent, ip string) (authResponse, error) {
	accessTok, exp, err := s.cfg.Tokens.IssueAccessToken(user.ID, user.Email, user.Roles)
	if err != nil {
		return authResponse{}, apperrors.Wrap(apperrors.CodeInternal, "issue access token", err)
	}
	rawRefresh, refreshHash, err := auth.GenerateRefreshToken()
	if err != nil {
		return authResponse{}, apperrors.Wrap(apperrors.CodeInternal, "generate refresh token", err)
	}
	if err := s.cfg.Store.StoreRefreshToken(ctx, user.ID, refreshHash, time.Now().UTC().Add(s.cfg.RefreshTTL), userAgent, ip); err != nil {
		return authResponse{}, err
	}
	return authResponse{
		AccessToken:  accessTok,
		RefreshToken: rawRefresh,
		TokenType:    "Bearer",
		ExpiresAt:    exp,
		User:         user,
	}, nil
}

type authedHandler func(http.ResponseWriter, *http.Request, *pkgauth.TokenClaims)

func (s *httpServer) requireAuth(next authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		bearer, ok := pkgauth.ExtractBearerToken(r.Header.Get("Authorization"))
		if !ok {
			s.writeError(w, r, apperrors.New(apperrors.CodeUnauthorized, "missing bearer token"))
			return
		}
		claims, err := s.cfg.Tokens.VerifyAccessToken(bearer)
		if err != nil {
			s.writeError(w, r, apperrors.New(apperrors.CodeUnauthorized, "invalid or expired token"))
			return
		}
		next(w, r, claims)
	}
}

func (s *httpServer) requireRole(role string, next authedHandler) http.HandlerFunc {
	return s.requireAuth(func(w http.ResponseWriter, r *http.Request, claims *pkgauth.TokenClaims) {
		if !pkgauth.HasRole(claims.Roles, role) {
			s.writeError(w, r, apperrors.New(apperrors.CodeForbidden, "insufficient permissions"))
			return
		}
		next(w, r, claims)
	})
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
		ctx := context.WithValue(r.Context(), ctxKeyRequestID, reqID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func requestIDFromContext(ctx context.Context) string {
	v, _ := ctx.Value(ctxKeyRequestID).(string)
	return v
}

func decodeJSON(body io.ReadCloser, dst any) error {
	defer body.Close()
	dec := json.NewDecoder(io.LimitReader(body, 64*1024))
	return dec.Decode(dst)
}

func (s *httpServer) writeError(w http.ResponseWriter, r *http.Request, err error) {
	status := apperrors.HTTPStatusFromError(err)
	code := apperrors.CodeInternal
	msg := "internal server error"
	if appErr, ok := errors.AsType[*apperrors.AppError](err); ok {
		code = appErr.Code
		msg = appErr.Message
	}
	if status >= http.StatusInternalServerError && s.cfg.Logger != nil && r != nil {
		logger.FromContext(r.Context(), s.cfg.Logger).Error("user-service internal error", "status", status, "error", err)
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

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || host == "" {
		host = r.RemoteAddr
	}
	if addr, pErr := netip.ParseAddr(strings.TrimSpace(host)); pErr == nil && (addr.IsLoopback() || addr.IsPrivate()) {
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			if first, _, ok := strings.Cut(xff, ","); ok {
				return strings.TrimSpace(first)
			}
			return xff
		}
	}
	return host
}

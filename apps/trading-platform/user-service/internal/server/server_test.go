package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"tickr/apps/trading-platform/user-service/internal/auth"
	"tickr/apps/trading-platform/user-service/internal/server"
	"tickr/apps/trading-platform/user-service/internal/store"
	pkgauth "tickr/pkg/auth"
	apperrors "tickr/pkg/errors"
	userv1 "tickr/shared/gen/go/user/v1"
)

type memUserStore struct {
	mu          sync.Mutex
	usersByID   map[string]memUser
	usersByMail map[string]string
	refresh     map[string]memRefresh
}

type memUser struct {
	rec  store.UserRecord
	hash string
}

type memRefresh struct {
	userID        string
	revokedAt     time.Time
	revokedReason string
	exp           time.Time
}

func newMemUserStore() *memUserStore {
	return &memUserStore{
		usersByID:   make(map[string]memUser),
		usersByMail: make(map[string]string),
		refresh:     make(map[string]memRefresh),
	}
}

func (m *memUserStore) RegisterUser(_ context.Context, email, displayName, password string) (store.UserRecord, error) {
	norm := strings.ToLower(strings.TrimSpace(email))
	hash, err := auth.HashPassword(password)
	if err != nil {
		return store.UserRecord{}, apperrors.New(apperrors.CodeInvalidArgument, err.Error())
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.usersByMail[norm]; exists {
		return store.UserRecord{}, apperrors.New(apperrors.CodeAlreadyExists, "email already registered")
	}
	id := uuid.NewString()
	now := time.Now().UTC()
	rec := store.UserRecord{
		ID:          id,
		Email:       norm,
		DisplayName: displayName,
		Status:      "ACTIVE",
		Roles:       []string{"USER"},
		Preferences: store.UserPreferences{DefaultExchange: "NSE-SIM", DefaultCurrency: "INR", Theme: "terminal-dark"},
		TradingAccounts: []store.TradingAccount{
			{ID: uuid.NewString(), UserID: id, Currency: "INR", Status: "ACTIVE", CreatedAt: now},
			{ID: uuid.NewString(), UserID: id, Currency: "USD", Status: "ACTIVE", CreatedAt: now},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	m.usersByMail[norm] = id
	m.usersByID[id] = memUser{rec: rec, hash: hash}
	return rec, nil
}

func (m *memUserStore) AuthenticateUser(_ context.Context, email, password string) (store.UserRecord, error) {
	norm := strings.ToLower(strings.TrimSpace(email))
	m.mu.Lock()
	id, ok := m.usersByMail[norm]
	u := m.usersByID[id]
	m.mu.Unlock()
	if !ok {
		auth.VerifyDummyPassword(password)
		return store.UserRecord{}, apperrors.New(apperrors.CodeUnauthorized, "invalid credentials")
	}
	match, err := auth.VerifyPassword(password, u.hash)
	if err != nil || !match {
		return store.UserRecord{}, apperrors.New(apperrors.CodeUnauthorized, "invalid credentials")
	}
	return u.rec, nil
}

func (m *memUserStore) StoreRefreshToken(_ context.Context, userID, tokenHash string, expiresAt time.Time, _, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refresh[tokenHash] = memRefresh{userID: userID, exp: expiresAt}
	return nil
}

func (m *memUserStore) ageRefreshToken(tokenHash string, by time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rt, ok := m.refresh[tokenHash]; ok && !rt.revokedAt.IsZero() {
		rt.revokedAt = rt.revokedAt.Add(-by)
		m.refresh[tokenHash] = rt
	}
}

func (m *memUserStore) RotateRefreshToken(_ context.Context, oldHash, newHash string, newExp time.Time, _, _ string) (store.UserRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	rt, ok := m.refresh[oldHash]
	if !ok || !rt.exp.After(now) {
		return store.UserRecord{}, apperrors.New(apperrors.CodeUnauthorized, "invalid refresh token")
	}
	if !rt.revokedAt.IsZero() {
		if rt.revokedReason == "ROTATED" && now.Sub(rt.revokedAt) <= 10*time.Second {
			rt.revokedReason = "ROTATED_GRACE"
			m.refresh[oldHash] = rt
			m.refresh[newHash] = memRefresh{userID: rt.userID, exp: newExp}
			return m.usersByID[rt.userID].rec, nil
		}
		if rt.revokedReason == "ROTATED" || rt.revokedReason == "ROTATED_GRACE" {
			for k, tok := range m.refresh {
				if tok.userID == rt.userID && tok.revokedAt.IsZero() {
					tok.revokedAt = now
					tok.revokedReason = "REVOKED"
					m.refresh[k] = tok
				}
			}
		}
		return store.UserRecord{}, apperrors.New(apperrors.CodeUnauthorized, "refresh token already revoked")
	}
	rt.revokedAt = now
	rt.revokedReason = "ROTATED"
	m.refresh[oldHash] = rt
	m.refresh[newHash] = memRefresh{userID: rt.userID, exp: newExp}
	return m.usersByID[rt.userID].rec, nil
}

func (m *memUserStore) RevokeRefreshToken(_ context.Context, tokenHash, expectedUserID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	rt, ok := m.refresh[tokenHash]
	if !ok || (expectedUserID != "" && rt.userID != expectedUserID) {
		return apperrors.New(apperrors.CodeUnauthorized, "refresh token not found")
	}
	if rt.revokedAt.IsZero() {
		rt.revokedAt = time.Now().UTC()
		rt.revokedReason = "LOGOUT"
	}
	m.refresh[tokenHash] = rt
	return nil
}

func (m *memUserStore) RevokeAllUserTokens(_ context.Context, userID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	for k, rt := range m.refresh {
		if rt.userID == userID && rt.revokedAt.IsZero() {
			rt.revokedAt = now
			rt.revokedReason = "REVOKED"
			m.refresh[k] = rt
		}
	}
	return nil
}

func (m *memUserStore) GetUserProfile(_ context.Context, userID string) (store.UserRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.usersByID[userID]
	if !ok {
		return store.UserRecord{}, apperrors.New(apperrors.CodeNotFound, "user not found")
	}
	return u.rec, nil
}

type spyProvisioner struct {
	called int
	lastID string
}

func (s *spyProvisioner) ProvisionInitialAccounts(_ context.Context, user store.UserRecord, _ string) error {
	s.called++
	s.lastID = user.ID
	return nil
}

func TestUserHTTPAuthLifecycleRBACAndAntiEnumeration(t *testing.T) {
	st := newMemUserStore()
	tm, _ := pkgauth.NewTokenManager("tickr-unit-test-secret-minimum-32ch", 15*time.Minute)
	prov := &spyProvisioner{}
	h := server.NewHTTPHandler(server.Config{
		Store:          st,
		Tokens:         tm,
		Limiter:        auth.NewRateLimiter(nil),
		Provisioner:    prov,
		RefreshTTL:     time.Hour,
		LoginRateLimit: 4,
	})

	// Register user even if client tries to smuggle role: ADMIN
	regBody := `{"email":"Trader@Tickr.dev","display_name":"Asha Trader","password":"StrongPassword!2026","roles":["ADMIN"]}`
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", bytes.NewBufferString(regBody)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d body=%s", rec.Code, rec.Body.String())
	}
	if prov.called != 1 {
		t.Fatalf("expected ProvisionInitialAccounts once, got %d", prov.called)
	}

	var authResp struct {
		AccessToken  string           `json:"access_token"`
		RefreshToken string           `json:"refresh_token"`
		User         store.UserRecord `json:"user"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &authResp); err != nil {
		t.Fatalf("decode register response: %v", err)
	}
	if len(authResp.User.Roles) != 1 || authResp.User.Roles[0] != "USER" {
		t.Fatalf("expected forced USER role only, got %+v", authResp.User.Roles)
	}
	if strings.Contains(rec.Body.String(), "password_hash") {
		t.Fatal("response leaked password_hash")
	}

	// Profile endpoint requires Bearer JWT
	unauthRec := httptest.NewRecorder()
	h.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, "/api/v1/users/me", nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", unauthRec.Code)
	}

	meReq := httptest.NewRequest(http.MethodGet, "/api/v1/users/me", nil)
	meReq.Header.Set("Authorization", "Bearer "+authResp.AccessToken)
	meRec := httptest.NewRecorder()
	h.ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /users/me, got %d", meRec.Code)
	}

	// RBAC: USER denied ADMIN endpoint with 403
	adminReq := httptest.NewRequest(http.MethodGet, "/api/v1/admin/users/"+authResp.User.ID, nil)
	adminReq.Header.Set("Authorization", "Bearer "+authResp.AccessToken)
	adminRec := httptest.NewRecorder()
	h.ServeHTTP(adminRec, adminReq)
	if adminRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for USER on admin route, got %d", adminRec.Code)
	}

	// Uniform error for nonexistent vs wrong password + rate limit check
	bad1 := httptest.NewRecorder()
	h.ServeHTTP(bad1, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewBufferString(`{"email":"nobody@tickr.dev","password":"StrongPassword!2026"}`)))
	bad2 := httptest.NewRecorder()
	h.ServeHTTP(bad2, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewBufferString(`{"email":"trader@tickr.dev","password":"WrongPassword!2026"}`)))
	if bad1.Code != http.StatusUnauthorized || bad2.Code != http.StatusUnauthorized || bad1.Body.String() != bad2.Body.String() {
		t.Fatalf("anti-enumeration check failed: bad1=(%d)%s bad2=(%d)%s", bad1.Code, bad1.Body.String(), bad2.Code, bad2.Body.String())
	}

	// Refresh rotation invalidates old refresh token
	refRec := httptest.NewRecorder()
	h.ServeHTTP(refRec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", bytes.NewBufferString(`{"refresh_token":"`+authResp.RefreshToken+`"}`)))
	if refRec.Code != http.StatusOK {
		t.Fatalf("refresh failed: %d %s", refRec.Code, refRec.Body.String())
	}
	var refreshed struct {
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.Unmarshal(refRec.Body.Bytes(), &refreshed)

	// Concurrent refresh inside 10s grace window succeeds for second browser tab;
	// reusing the rotated token AFTER 10s fails 401 and revokes all active tokens.
	graceRec := httptest.NewRecorder()
	h.ServeHTTP(graceRec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", bytes.NewBufferString(`{"refresh_token":"`+authResp.RefreshToken+`"}`)))
	if graceRec.Code != http.StatusOK {
		t.Fatalf("expected 200 within 10s refresh grace window, got %d body=%s", graceRec.Code, graceRec.Body.String())
	}
	st.ageRefreshToken(auth.HashRefreshToken(authResp.RefreshToken), 15*time.Second)

	reuseRec := httptest.NewRecorder()
	h.ServeHTTP(reuseRec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", bytes.NewBufferString(`{"refresh_token":"`+authResp.RefreshToken+`"}`)))
	if reuseRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when reusing rotated refresh token past grace window, got %d", reuseRec.Code)
	}
	// Session issued before late reuse must have been revoked too.
	victimRec := httptest.NewRecorder()
	h.ServeHTTP(victimRec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", bytes.NewBufferString(`{"refresh_token":"`+refreshed.RefreshToken+`"}`)))
	if victimRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected active session revoked after post-grace reuse, got %d", victimRec.Code)
	}

	// Re-login to get a fresh token and verify Logout revokes with ZERO grace window.
	loginRec := httptest.NewRecorder()
	h.ServeHTTP(loginRec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewBufferString(`{"email":"trader@tickr.dev","password":"StrongPassword!2026"}`)))
	if loginRec.Code != http.StatusOK {
		t.Fatalf("re-login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var loginResp struct {
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)

	outRec := httptest.NewRecorder()
	h.ServeHTTP(outRec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", bytes.NewBufferString(`{"refresh_token":"`+loginResp.RefreshToken+`"}`)))
	if outRec.Code != http.StatusOK {
		t.Fatalf("logout failed: %d %s", outRec.Code, outRec.Body.String())
	}
	afterOut := httptest.NewRecorder()
	h.ServeHTTP(afterOut, httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", bytes.NewBufferString(`{"refresh_token":"`+loginResp.RefreshToken+`"}`)))
	if afterOut.Code != http.StatusUnauthorized {
		t.Fatalf("expected immediate 401 after logout, got %d", afterOut.Code)
	}

	// gRPC VerifyAccessToken check
	grpcSrv := server.NewGRPCServer(st, tm)
	vResp, err := grpcSrv.VerifyAccessToken(context.Background(), &userv1.VerifyAccessTokenRequest{AccessToken: authResp.AccessToken})
	if err != nil || !vResp.Valid || vResp.UserId != authResp.User.ID {
		t.Fatalf("gRPC VerifyAccessToken failed: %+v err=%v", vResp, err)
	}
}

func TestUserRegisterRateLimit429AndUntrustedXFFIgnored(t *testing.T) {
	st := newMemUserStore()
	tm, _ := pkgauth.NewTokenManager("tickr-unit-test-secret-minimum-32ch", 15*time.Minute)
	h := server.NewHTTPHandler(server.Config{
		Store:          st,
		Tokens:         tm,
		Limiter:        auth.NewRateLimiter(nil),
		RefreshTTL:     time.Hour,
		LoginRateLimit: 2,
	})

	// Untrusted public RemoteAddr sending varying spoofed X-Forwarded-For headers must still be rate limited on 3rd attempt.
	for i := 0; i < 3; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", bytes.NewBufferString(`{"email":"bad-payload"`))
		req.RemoteAddr = "203.0.113.10:50000"
		req.Header.Set("X-Forwarded-For", "198.51.100."+string(rune('1'+i)))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if i < 2 && rec.Code != http.StatusBadRequest {
			t.Fatalf("attempt %d expected 400 invalid JSON, got %d", i, rec.Code)
		}
		if i == 2 && rec.Code != http.StatusTooManyRequests {
			t.Fatalf("attempt 2 expected 429 Too Many Requests, got %d body=%s", rec.Code, rec.Body.String())
		}
	}
}

type failingProvisioner struct {
	mu   sync.Mutex
	fail bool
	hits int
}

func (f *failingProvisioner) ProvisionInitialAccounts(_ context.Context, _ store.UserRecord, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hits++
	if f.fail {
		return apperrors.New(apperrors.CodeUnavailable, "ledger down")
	}
	return nil
}

func TestUserLoginNoCrossIPLockoutAndResilientRegister(t *testing.T) {
	st := newMemUserStore()
	tm, _ := pkgauth.NewTokenManager("tickr-unit-test-secret-minimum-32ch", 15*time.Minute)
	prov := &failingProvisioner{fail: true}
	h := server.NewHTTPHandler(server.Config{
		Store:          st,
		Tokens:         tm,
		Limiter:        auth.NewRateLimiter(nil),
		Provisioner:    prov,
		RefreshTTL:     time.Hour,
		LoginRateLimit: 2,
	})

	// Register succeeds with 201 even when initial ledger provisioning fails transiently (no 503 strand).
	regReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", bytes.NewBufferString(`{"email":"victim@tickr.dev","display_name":"Victim","password":"StrongPassword!2026"}`))
	regReq.RemoteAddr = "198.51.100.5:1000"
	regRec := httptest.NewRecorder()
	h.ServeHTTP(regRec, regReq)
	if regRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created even when ledger provisioning fails transiently, got %d body=%s", regRec.Code, regRec.Body.String())
	}

	// Attacker exhausts bad login limit for victim@tickr.dev from IP A.
	for i := 0; i < 3; i++ {
		badReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewBufferString(`{"email":"victim@tickr.dev","password":"WrongPassword!"}`))
		badReq.RemoteAddr = "198.51.100.99:2000"
		badRec := httptest.NewRecorder()
		h.ServeHTTP(badRec, badReq)
		if i == 2 && badRec.Code != http.StatusTooManyRequests {
			t.Fatalf("expected attacker IP to be throttled 429, got %d", badRec.Code)
		}
	}

	// Legitimate victim logging in from IP B is NOT locked out and heals provisioning idempotently.
	prov.mu.Lock()
	prov.fail = false
	prov.mu.Unlock()
	okReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewBufferString(`{"email":"victim@tickr.dev","password":"StrongPassword!2026"}`))
	okReq.RemoteAddr = "203.0.113.42:3000"
	okRec := httptest.NewRecorder()
	h.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected legitimate user from separate IP to succeed, got %d body=%s", okRec.Code, okRec.Body.String())
	}
}

package auth

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAdminAuthMiddleware(t *testing.T) {
	secret := "test-admin-jwt-secret"
	apiKey := "test-admin-api-key"

	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Actor", ActorFromContext(r.Context()))
		w.WriteHeader(http.StatusOK)
	})

	// Fail closed when unconfigured
	unconfigured := Middleware(Config{})(okHandler)
	rec := httptest.NewRecorder()
	unconfigured.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when auth unconfigured, got %d", rec.Code)
	}

	protected := Middleware(Config{JWTSecret: secret, APIKey: apiKey})(okHandler)

	// Missing credentials -> 401
	rec = httptest.NewRecorder()
	protected.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when unauthenticated, got %d", rec.Code)
	}

	// Non-admin role -> 403
	traderToken, err := SignHS256JWT(Claims{Sub: "user-1", Role: "trader", Exp: time.Now().Add(time.Hour).Unix()}, secret)
	if err != nil {
		t.Fatalf("sign trader jwt: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+traderToken)
	rec = httptest.NewRecorder()
	protected.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for trader role, got %d", rec.Code)
	}

	// Expired admin token -> 401
	expiredToken, _ := SignHS256JWT(Claims{Sub: "admin-1", Role: "admin", Exp: time.Now().Add(-time.Minute).Unix()}, secret)
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+expiredToken)
	rec = httptest.NewRecorder()
	protected.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for expired token, got %d", rec.Code)
	}

	// Valid admin JWT -> 200
	adminToken, _ := SignHS256JWT(Claims{Sub: "admin-1", Role: "admin", Exp: time.Now().Add(time.Hour).Unix()}, secret)
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	rec = httptest.NewRecorder()
	protected.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("X-Actor") != "admin-1" {
		t.Fatalf("expected 200 with actor admin-1, got %d actor=%q", rec.Code, rec.Header().Get("X-Actor"))
	}

	// Valid API key -> 200
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Admin-API-Key", apiKey)
	rec = httptest.NewRecorder()
	protected.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid api key, got %d", rec.Code)
	}

	// Missing credentials return 401 and must not lock out the proxy IP
	for i := 0; i < 15; i++ {
		noCredReq := httptest.NewRequest(http.MethodGet, "/", nil)
		noCredReq.RemoteAddr = "198.51.100.88:4444"
		noCredRec := httptest.NewRecorder()
		protected.ServeHTTP(noCredRec, noCredReq)
		if noCredRec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for empty credentials attempt %d, got %d", i, noCredRec.Code)
		}
	}

	// Valid API key after missing-cred requests succeeds immediately and clears limiter state
	goodAfterEmpty := httptest.NewRequest(http.MethodGet, "/", nil)
	goodAfterEmpty.RemoteAddr = "198.51.100.88:4444"
	goodAfterEmpty.Header.Set("X-Admin-API-Key", apiKey)
	goodRec := httptest.NewRecorder()
	protected.ServeHTTP(goodRec, goodAfterEmpty)
	if goodRec.Code != http.StatusOK {
		t.Fatalf("expected 200 after empty-credential requests, got %d", goodRec.Code)
	}

	// Repeated bad API keys from the same IP are throttled with 429
	for i := 0; i < 11; i++ {
		badReq := httptest.NewRequest(http.MethodGet, "/", nil)
		badReq.RemoteAddr = "198.51.100.77:5555"
		badReq.Header.Set("X-Admin-API-Key", "wrong-key")
		badRec := httptest.NewRecorder()
		protected.ServeHTTP(badRec, badReq)
		if i == 10 && badRec.Code != http.StatusTooManyRequests {
			t.Fatalf("expected 429 rate limit after repeated failed admin auth, got %d", badRec.Code)
		}
	}
}

func TestAdminAuthLimiterBoundedEntries(t *testing.T) {
	lim := newAdminAuthLimiter(5, time.Minute)
	now := time.Now().UTC()
	for i := 0; i < maxLimiterEntries+50; i++ {
		lim.recordFailure(fmt.Sprintf("ip-%d", i), now.Add(time.Duration(i)*time.Millisecond))
	}
	if len(lim.entries) > maxLimiterEntries {
		t.Fatalf("expected entries capped at %d, got %d", maxLimiterEntries, len(lim.entries))
	}
}

func TestClaimsIsAdminAcceptsUserServiceRolesClaim(t *testing.T) {
	if !(Claims{Roles: []string{"USER", "ADMIN"}}).IsAdmin() || !(Claims{Role: "admin"}).IsAdmin() {
		t.Fatal("admin claims rejected")
	}
	if (Claims{Role: "trader", Roles: []string{"USER"}}).IsAdmin() {
		t.Fatal("non-admin accepted")
	}
}

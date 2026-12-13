// Package auth enforces fail-closed administrator authentication and RBAC for market-admin-service.
package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

type ctxKey string

const actorIDKey ctxKey = "admin_actor_id"

// Claims represents verified JWT claims.
type Claims struct {
	Sub   string   `json:"sub"`
	Role  string   `json:"role"`
	Roles []string `json:"roles,omitempty"` // claim issued by user-service access tokens
	Exp   int64    `json:"exp"`
}

// IsAdmin reports whether either role claim grants administrator access.
func (c Claims) IsAdmin() bool {
	if strings.EqualFold(c.Role, "admin") {
		return true
	}
	for _, r := range c.Roles {
		if strings.EqualFold(strings.TrimSpace(r), "admin") {
			return true
		}
	}
	return false
}

// Config holds authentication verification secrets (injected via environment variables).
type Config struct {
	JWTSecret string
	APIKey    string
}

// ActorFromContext returns the authenticated administrator identifier if present.
func ActorFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(actorIDKey).(string)
	return v
}

type adminAuthLimiter struct {
	mu      sync.Mutex
	max     int
	window  time.Duration
	entries map[string]authLimitEntry
}

type authLimitEntry struct {
	count   int
	resetAt time.Time
}

func newAdminAuthLimiter(max int, window time.Duration) *adminAuthLimiter {
	return &adminAuthLimiter{max: max, window: window, entries: make(map[string]authLimitEntry)}
}

func (l *adminAuthLimiter) isBlocked(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[key]
	if !ok || now.After(e.resetAt) {
		return false
	}
	return e.count >= l.max
}

func (l *adminAuthLimiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, key)
}

const maxLimiterEntries = 10000

func (l *adminAuthLimiter) recordFailure(key string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[key]
	if !ok || now.After(e.resetAt) {
		if !ok && len(l.entries) >= maxLimiterEntries {
			for k, v := range l.entries {
				if now.After(v.resetAt) {
					delete(l.entries, k)
				}
			}
			if len(l.entries) >= maxLimiterEntries {
				var oldestKey string
				var oldestTime time.Time
				first := true
				for k, v := range l.entries {
					if first || v.resetAt.Before(oldestTime) {
						oldestKey = k
						oldestTime = v.resetAt
						first = false
					}
				}
				if oldestKey != "" {
					delete(l.entries, oldestKey)
				}
			}
		}
		e = authLimitEntry{resetAt: now.Add(l.window)}
	}
	e.count++
	l.entries[key] = e
}

func clientHostIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

// Middleware protects admin routes, failing closed when no credentials are configured
// and throttling repeated authentication failures per IP to prevent key brute-forcing.
func Middleware(cfg Config) func(http.Handler) http.Handler {
	limiter := newAdminAuthLimiter(10, time.Minute)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if cfg.JWTSecret == "" && cfg.APIKey == "" {
				writeAuthErr(w, http.StatusServiceUnavailable, "admin authentication not configured")
				return
			}

			ip := clientHostIP(r)
			now := time.Now().UTC()
			if limiter.isBlocked(ip, now) {
				writeAuthErr(w, http.StatusTooManyRequests, "too many failed authentication attempts; retry later")
				return
			}

			if apiKey := strings.TrimSpace(r.Header.Get("X-Admin-API-Key")); apiKey != "" && cfg.APIKey != "" {
				if subtle.ConstantTimeCompare([]byte(apiKey), []byte(cfg.APIKey)) == 1 {
					limiter.reset(ip)
					ctx := context.WithValue(r.Context(), actorIDKey, "api-key-admin")
					next.ServeHTTP(w, r.WithContext(ctx))
					return
				}
				limiter.recordFailure(ip, now)
				writeAuthErr(w, http.StatusUnauthorized, "invalid admin api key")
				return
			}

			authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
			if authHeader == "" {
				// Empty credentials (e.g. unauthenticated browser status polls before key entry)
				// must return 401 without exhausting the proxy IP's brute-force budget.
				writeAuthErr(w, http.StatusUnauthorized, "missing bearer token or admin api key")
				return
			}
			if !strings.HasPrefix(authHeader, "Bearer ") {
				limiter.recordFailure(ip, now)
				writeAuthErr(w, http.StatusUnauthorized, "missing bearer token or admin api key")
				return
			}
			if cfg.JWTSecret == "" {
				limiter.recordFailure(ip, now)
				writeAuthErr(w, http.StatusUnauthorized, "bearer authentication not enabled")
				return
			}

			token := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
			claims, err := VerifyHS256JWT(token, cfg.JWTSecret, now)
			if err != nil {
				limiter.recordFailure(ip, now)
				writeAuthErr(w, http.StatusUnauthorized, err.Error())
				return
			}
			if !claims.IsAdmin() {
				writeAuthErr(w, http.StatusForbidden, "administrator role required")
				return
			}

			limiter.reset(ip)
			actor := claims.Sub
			if actor == "" {
				actor = "jwt-admin"
			}
			ctx := context.WithValue(r.Context(), actorIDKey, actor)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// VerifyHS256JWT verifies an HMAC-SHA256 JWT token without external dependencies.
func VerifyHS256JWT(token, secret string, now time.Time) (Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return Claims{}, fmt.Errorf("malformed jwt")
	}

	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return Claims{}, fmt.Errorf("invalid jwt header")
	}
	var hdr struct {
		Alg string `json:"alg"`
	}
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil || hdr.Alg != "HS256" {
		return Claims{}, fmt.Errorf("unsupported jwt algorithm")
	}

	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(parts[0] + "." + parts[1]))
	expectedSig := mac.Sum(nil)

	gotSig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return Claims{}, fmt.Errorf("invalid jwt signature encoding")
	}
	if !hmac.Equal(gotSig, expectedSig) {
		return Claims{}, fmt.Errorf("invalid jwt signature")
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return Claims{}, fmt.Errorf("invalid jwt payload")
	}
	var claims Claims
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return Claims{}, fmt.Errorf("invalid jwt claims")
	}
	if claims.Exp == 0 || now.Unix() >= claims.Exp {
		return Claims{}, fmt.Errorf("jwt expired")
	}
	return claims, nil
}

// SignHS256JWT creates an HMAC-SHA256 JWT token (useful for testing and admin tooling).
func SignHS256JWT(claims Claims, secret string) (string, error) {
	hdrJSON, err := json.Marshal(map[string]string{"alg": "HS256", "typ": "JWT"})
	if err != nil {
		return "", err
	}
	payloadJSON, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	unsigned := base64.RawURLEncoding.EncodeToString(hdrJSON) + "." + base64.RawURLEncoding.EncodeToString(payloadJSON)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(unsigned))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return unsigned + "." + sig, nil
}

func writeAuthErr(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

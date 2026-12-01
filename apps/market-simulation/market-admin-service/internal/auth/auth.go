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
	"net/http"
	"strings"
	"time"
)

type ctxKey string

const actorIDKey ctxKey = "admin_actor_id"

// Claims represents verified JWT claims.
type Claims struct {
	Sub  string `json:"sub"`
	Role string `json:"role"`
	Exp  int64  `json:"exp"`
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

// Middleware protects admin routes, failing closed when no credentials are configured.
func Middleware(cfg Config) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if cfg.JWTSecret == "" && cfg.APIKey == "" {
				writeAuthErr(w, http.StatusServiceUnavailable, "admin authentication not configured")
				return
			}

			if apiKey := strings.TrimSpace(r.Header.Get("X-Admin-API-Key")); apiKey != "" && cfg.APIKey != "" {
				if subtle.ConstantTimeCompare([]byte(apiKey), []byte(cfg.APIKey)) == 1 {
					ctx := context.WithValue(r.Context(), actorIDKey, "api-key-admin")
					next.ServeHTTP(w, r.WithContext(ctx))
					return
				}
				writeAuthErr(w, http.StatusUnauthorized, "invalid admin api key")
				return
			}

			authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
			if !strings.HasPrefix(authHeader, "Bearer ") {
				writeAuthErr(w, http.StatusUnauthorized, "missing bearer token or admin api key")
				return
			}
			if cfg.JWTSecret == "" {
				writeAuthErr(w, http.StatusUnauthorized, "bearer authentication not enabled")
				return
			}

			token := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
			claims, err := VerifyHS256JWT(token, cfg.JWTSecret, time.Now().UTC())
			if err != nil {
				writeAuthErr(w, http.StatusUnauthorized, err.Error())
				return
			}
			if !strings.EqualFold(claims.Role, "admin") {
				writeAuthErr(w, http.StatusForbidden, "administrator role required")
				return
			}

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

package server

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"tickr/apps/trading-platform/notification-service/internal/service"
	pkgauth "tickr/pkg/auth"
	"tickr/pkg/health"
	"tickr/pkg/metrics"
)

// NewHTTPHandler constructs notification-service health, metrics, and user notification endpoints.
func NewHTTPHandler(proc *service.Processor, tokens *pkgauth.TokenManager, probe *health.Probe, reg *metrics.Registry) http.Handler {
	mux := http.NewServeMux()
	if probe != nil {
		mux.Handle("GET /healthz", probe.Handler())
		mux.Handle("GET /readyz", probe.Handler())
	}
	if reg != nil {
		mux.Handle("GET /metrics", reg.Handler())
	}
	mux.HandleFunc("GET /api/v1/notifications", func(w http.ResponseWriter, r *http.Request) {
		userID := strings.TrimSpace(r.Header.Get("X-Verified-User-ID"))
		if userID == "" {
			tok, ok := pkgauth.ExtractBearerToken(r.Header.Get("Authorization"))
			if !ok || tokens == nil {
				writeErr(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
				return
			}
			claims, err := tokens.VerifyAccessToken(tok)
			if err != nil {
				writeErr(w, http.StatusUnauthorized, "UNAUTHORIZED", "invalid or expired token")
				return
			}
			userID = claims.UserID
		}
		channel := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("channel")))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		items, err := proc.ListNotifications(r.Context(), userID, channel, limit)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "INTERNAL_ERROR", err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"user_id":       userID,
			"notifications": items,
		})
	})
	return mux
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{
			"code":    code,
			"message": msg,
		},
	})
}

// Package server implements the Market Data REST (/api/v1/market/*) and gRPC (MarketDataService) handlers.
package server

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"tickr/apps/market-simulation/market-data-api/internal/service"
	apperrors "tickr/pkg/errors"
	"tickr/pkg/logger"
)

// HTTPHandler serves all documented /api/v1/market/* endpoints.
type HTTPHandler struct {
	repo service.Repository
}

// NewHTTPHandler constructs an HTTPHandler backed by repo.
func NewHTTPHandler(repo service.Repository) *HTTPHandler {
	return &HTTPHandler{repo: repo}
}

// RequestIDMiddleware ensures every HTTP request carries an X-Request-ID header and log context.
func RequestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := strings.TrimSpace(r.Header.Get("X-Request-ID"))
		if reqID == "" {
			reqID = uuid.NewString()
		}
		w.Header().Set("X-Request-ID", reqID)
		ctx := logger.WithRequestID(r.Context(), reqID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RegisterRoutes mounts the versioned Market Data REST routes onto mux.
func (h *HTTPHandler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/market/exchanges", h.listExchanges)
	mux.HandleFunc("GET /api/v1/market/instruments", h.listInstruments)
	mux.HandleFunc("GET /api/v1/market/instruments/{symbol}", h.getInstrument)
	mux.HandleFunc("GET /api/v1/market/quotes/{symbol}", h.getQuote)
	mux.HandleFunc("GET /api/v1/market/quotes/{symbol}/history", h.getQuoteHistory)
	mux.HandleFunc("GET /api/v1/market/candles/{symbol}", h.getCandles)
	mux.HandleFunc("GET /api/v1/market/orderbook/{symbol}", h.getOrderBook)
	mux.HandleFunc("GET /api/v1/market/sessions", h.getSessions)
}

func (h *HTTPHandler) listExchanges(w http.ResponseWriter, r *http.Request) {
	exchanges, err := h.repo.ListExchanges(r.Context())
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"exchanges": exchanges})
}

func (h *HTTPHandler) listInstruments(w http.ResponseWriter, r *http.Request) {
	exchange := r.URL.Query().Get("exchange")
	status := r.URL.Query().Get("status")
	items, err := h.repo.ListInstruments(r.Context(), exchange, status)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"instruments": items})
}

func (h *HTTPHandler) getInstrument(w http.ResponseWriter, r *http.Request) {
	symbol := r.PathValue("symbol")
	exchange := r.URL.Query().Get("exchange")
	inst, err := h.repo.GetInstrument(r.Context(), exchange, symbol)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"instrument": inst})
}

func (h *HTTPHandler) getQuote(w http.ResponseWriter, r *http.Request) {
	symbol := r.PathValue("symbol")
	exchange := r.URL.Query().Get("exchange")
	q, err := h.repo.GetQuote(r.Context(), exchange, symbol)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"quote": q})
}

func (h *HTTPHandler) getQuoteHistory(w http.ResponseWriter, r *http.Request) {
	q, err := parseHistoryQuery(r)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	history, total, err := h.repo.GetQuoteHistory(r.Context(), q)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"quotes": history,
		"pagination": map[string]int{
			"limit":  q.Limit,
			"offset": q.Offset,
			"total":  total,
		},
	})
}

func (h *HTTPHandler) getCandles(w http.ResponseWriter, r *http.Request) {
	q, err := parseHistoryQuery(r)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	candles, err := h.repo.GetCandles(r.Context(), q)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"candles": candles,
		"pagination": map[string]int{
			"limit":  q.Limit,
			"offset": q.Offset,
		},
	})
}

func (h *HTTPHandler) getOrderBook(w http.ResponseWriter, r *http.Request) {
	symbol := r.PathValue("symbol")
	exchange := r.URL.Query().Get("exchange")
	depth, err := parseIntQueryStrict(r, "depth", 5, 1, 20)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	book, err := h.repo.GetOrderBook(r.Context(), exchange, symbol, depth)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"orderbook": book})
}

func (h *HTTPHandler) getSessions(w http.ResponseWriter, r *http.Request) {
	exchange := r.URL.Query().Get("exchange")
	sessions, err := h.repo.GetSessions(r.Context(), exchange)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
}

func parseHistoryQuery(r *http.Request) (service.HistoryQuery, error) {
	limit, err := parseIntQueryStrict(r, "limit", 100, 1, 1000)
	if err != nil {
		return service.HistoryQuery{}, err
	}
	offset, err := parseIntQueryStrict(r, "offset", 0, 0, 100000)
	if err != nil {
		return service.HistoryQuery{}, err
	}
	from, err := parseTimeQuery(r, "from")
	if err != nil {
		return service.HistoryQuery{}, err
	}
	to, err := parseTimeQuery(r, "to")
	if err != nil {
		return service.HistoryQuery{}, err
	}
	if from != nil && to != nil && from.After(*to) {
		return service.HistoryQuery{}, apperrors.New(apperrors.CodeInvalidArgument, "'from' must not be after 'to'")
	}

	return service.HistoryQuery{
		ExchangeID: r.URL.Query().Get("exchange"),
		Symbol:     r.PathValue("symbol"),
		Interval:   r.URL.Query().Get("interval"),
		Limit:      limit,
		Offset:     offset,
		From:       from,
		To:         to,
	}, nil
}

func parseIntQueryStrict(r *http.Request, name string, fallback, minVal, maxVal int) (int, error) {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return fallback, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < minVal || v > maxVal {
		return 0, apperrors.New(apperrors.CodeInvalidArgument, name+" must be an integer between "+strconv.Itoa(minVal)+" and "+strconv.Itoa(maxVal))
	}
	return v, nil
}

func parseTimeQuery(r *http.Request, name string) (*time.Time, error) {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return nil, nil
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return nil, apperrors.New(apperrors.CodeInvalidArgument, name+" must be a valid RFC3339 timestamp")
	}
	utc := parsed.UTC()
	return &utc, nil
}

func writeErr(w http.ResponseWriter, r *http.Request, err error) {
	code := apperrors.HTTPStatusFromError(err)
	writeJSON(w, code, map[string]any{
		"error":      err.Error(),
		"request_id": w.Header().Get("X-Request-ID"),
		"path":       r.URL.Path,
	})
}

func writeJSON(w http.ResponseWriter, code int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(payload)
}

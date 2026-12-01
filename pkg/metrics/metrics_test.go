package metrics

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMetricsMiddlewareAndScrape(t *testing.T) {
	reg := NewRegistry("market-data-api")

	mux := http.NewServeMux()
	mux.HandleFunc("GET /ping", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.Handle("GET /metrics", reg.Handler())

	wrapped := reg.HTTPMiddleware(mux)

	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ping", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /ping, got %d", rec.Code)
	}

	scrape := httptest.NewRecorder()
	wrapped.ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if scrape.Code != http.StatusOK {
		t.Fatalf("expected 200 on /metrics, got %d", scrape.Code)
	}
	if !strings.Contains(scrape.Body.String(), "tickr_http_requests_total") {
		t.Fatal("expected tickr_http_requests_total in prometheus output")
	}
}

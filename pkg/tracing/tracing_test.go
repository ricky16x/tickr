package tracing

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestInitNoopAndStdoutExporters(t *testing.T) {
	ctx := context.Background()

	shutdown, err := Init(ctx, Options{ServiceName: "test-svc", Enabled: false})
	if err != nil {
		t.Fatalf("unexpected error initializing noop tracer: %v", err)
	}
	if err := shutdown(ctx); err != nil {
		t.Fatalf("unexpected shutdown error: %v", err)
	}

	var buf bytes.Buffer
	shutdown, err = Init(ctx, Options{
		ServiceName: "test-svc",
		Environment: "test",
		Enabled:     true,
		Writer:      &buf,
	})
	if err != nil {
		t.Fatalf("unexpected error initializing stdout tracer: %v", err)
	}

	_, span := Tracer("pkg/tracing/test").Start(ctx, "sample-op")
	span.End()

	if err := shutdown(ctx); err != nil {
		t.Fatalf("unexpected shutdown error: %v", err)
	}
	if buf.Len() == 0 {
		t.Fatal("expected stdout trace span output on shutdown")
	}
}

func TestHTTPMiddlewareAndHeaderInjection(t *testing.T) {
	ctx := context.Background()
	var buf bytes.Buffer
	shutdown, err := Init(ctx, Options{
		ServiceName: "api-gateway",
		Environment: "test",
		Enabled:     true,
		Writer:      &buf,
	})
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}

	h := HTTPMiddleware("api-gateway", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out := make(http.Header)
		InjectHTTPHeaders(r.Context(), out)
		if r.URL.Path == "/api/v1/test" && out.Get("Traceparent") == "" {
			t.Fatalf("expected non-empty Traceparent header inside traced handler")
		}
		w.WriteHeader(http.StatusOK)
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /healthz, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/test", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/v1/test, got %d", rec.Code)
	}

	if err := shutdown(ctx); err != nil {
		t.Fatalf("shutdown failed: %v", err)
	}
	if !bytes.Contains(buf.Bytes(), []byte("GET /api/v1/test")) {
		t.Fatalf("expected traced span for GET /api/v1/test, got: %s", buf.String())
	}
	if bytes.Contains(buf.Bytes(), []byte("/healthz")) {
		t.Fatalf("did not expect span for /healthz probe")
	}
}

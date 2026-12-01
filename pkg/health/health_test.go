package health

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"tickr/pkg/logger"
	"google.golang.org/grpc"
)

func TestProbeEndpoints(t *testing.T) {
	probe := NewProbe("api-gateway")
	handler := probe.Handler()

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /healthz, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /readyz, got %d", rec.Code)
	}

	probe.SetReady(false)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when not ready, got %d", rec.Code)
	}

	probe.SetReady(true)
	probe.RegisterCheck("postgres", func(context.Context) error {
		return errors.New("connection refused")
	})
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on failing check, got %d", rec.Code)
	}
}

func TestServeHTTPAndGRPCGracefulShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	probe := NewProbe("test-svc")
	log := logger.New("test-svc", "info", io.Discard)
	grpcSrv := grpc.NewServer()

	errCh := make(chan error, 1)
	go func() {
		errCh <- ServeHTTPAndGRPC(ctx, "127.0.0.1:0", probe.Handler(), "127.0.0.1:0", grpcSrv, probe, 2*time.Second, log)
	}()

	time.Sleep(100 * time.Millisecond)
	cancel()

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("expected clean shutdown, got error: %v", err)
		}
		if probe.IsReady() {
			t.Fatal("expected probe to be marked not ready after shutdown")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for graceful shutdown")
	}
}

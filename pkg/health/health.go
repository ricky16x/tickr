// Package health provides standard liveness (/healthz), readiness (/readyz),
// and graceful HTTP server lifecycle management for TICKR Go services.
package health

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/tickr/tickr/pkg/config"
	"github.com/tickr/tickr/pkg/logger"
)

// Checker validates whether a service dependency is ready.
type Checker func(ctx context.Context) error

// Probe tracks service readiness state and executes HTTP health/readiness endpoints.
type Probe struct {
	serviceName string
	ready       atomic.Bool
	checks      map[string]Checker
}

// NewProbe creates a Probe initialized in a ready state unless overridden.
func NewProbe(serviceName string) *Probe {
	p := &Probe{
		serviceName: serviceName,
		checks:      make(map[string]Checker),
	}
	p.ready.Store(true)
	return p
}

// SetReady updates the probe readiness flag (for example during graceful shutdown).
func (p *Probe) SetReady(ready bool) {
	p.ready.Store(ready)
}

// RegisterCheck registers a named dependency readiness check.
func (p *Probe) RegisterCheck(name string, fn Checker) {
	if fn != nil {
		p.checks[name] = fn
	}
}

// Handler returns an http.ServeMux with /healthz and /readyz routes.
func (p *Probe) Handler() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", p.handleHealthz)
	mux.HandleFunc("GET /readyz", p.handleReadyz)
	return mux
}

func (p *Probe) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "alive",
		"service": p.serviceName,
	})
}

func (p *Probe) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if !p.ready.Load() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"status":  "not_ready",
			"service": p.serviceName,
		})
		return
	}

	details := make(map[string]string, len(p.checks))
	for name, fn := range p.checks {
		if err := fn(r.Context()); err != nil {
			details[name] = err.Error()
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"status":  "degraded",
				"service": p.serviceName,
				"checks":  details,
			})
			return
		}
		details[name] = "ok"
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ready",
		"service": p.serviceName,
		"checks":  details,
	})
}

func writeJSON(w http.ResponseWriter, code int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(payload)
}

// ServeWithGracefulShutdown runs the HTTP server until SIGINT/SIGTERM or ctx cancellation,
// then marks the probe unready and shuts down cleanly within shutdownTimeout.
func ServeWithGracefulShutdown(
	ctx context.Context,
	addr string,
	handler http.Handler,
	probe *Probe,
	shutdownTimeout time.Duration,
	log *slog.Logger,
) error {
	sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("http server listening", "addr", addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		return err
	case <-sigCtx.Done():
		if probe != nil {
			probe.SetReady(false)
		}
		log.Info("shutting down http server")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			return err
		}
		return <-errCh
	}
}

// RunBootstrap loads configuration, initializes structured logging and health probes,
// and runs the HTTP health server until a termination signal is received.
func RunBootstrap(serviceName string) int {
	cfg, err := config.Load(serviceName)
	if err != nil {
		return 1
	}
	log := logger.New(cfg.ServiceName, cfg.LogLevel, os.Stdout)
	probe := NewProbe(cfg.ServiceName)

	if err := ServeWithGracefulShutdown(
		context.Background(),
		cfg.HTTPAddr,
		probe.Handler(),
		probe,
		cfg.ShutdownTimeout,
		log,
	); err != nil {
		log.Error("server exited with error", "error", err)
		return 1
	}
	return 0
}

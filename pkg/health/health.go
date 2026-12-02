// Package health provides standard liveness (/healthz), readiness (/readyz),
// and graceful HTTP + gRPC server lifecycle management for TICKR Go services.
package health

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"tickr/pkg/config"
	"tickr/pkg/logger"
	"tickr/pkg/tracing"
	"google.golang.org/grpc"
)

// Checker validates whether a service dependency is ready.
type Checker func(ctx context.Context) error

// Probe tracks service readiness state and executes HTTP health/readiness endpoints.
type Probe struct {
	serviceName string
	ready       atomic.Bool
	mu          sync.RWMutex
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

// IsReady reports whether the probe is currently marked ready.
func (p *Probe) IsReady() bool {
	return p.ready.Load()
}

// RegisterCheck registers a named dependency readiness check.
func (p *Probe) RegisterCheck(name string, fn Checker) {
	if fn == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.checks[name] = fn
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

	p.mu.RLock()
	snapshot := make(map[string]Checker, len(p.checks))
	for k, v := range p.checks {
		snapshot[k] = v
	}
	p.mu.RUnlock()

	details := make(map[string]string, len(snapshot))
	for name, fn := range snapshot {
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
	return ServeHTTPAndGRPC(ctx, addr, handler, "", nil, probe, shutdownTimeout, log)
}

// ServeHTTPAndGRPC runs an HTTP server and an optional gRPC server concurrently,
// coordinating graceful shutdown on SIGINT, SIGTERM, or ctx cancellation.
func ServeHTTPAndGRPC(
	ctx context.Context,
	httpAddr string,
	httpHandler http.Handler,
	grpcAddr string,
	grpcServer *grpc.Server,
	probe *Probe,
	shutdownTimeout time.Duration,
	log *slog.Logger,
) error {
	if log == nil {
		log = slog.Default()
	}
	sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if probe != nil && probe.serviceName != "" && httpHandler != nil {
		httpHandler = tracing.HTTPMiddleware(probe.serviceName, httpHandler)
	}

	srv := &http.Server{
		Addr:              httpAddr,
		Handler:           httpHandler,
		ReadHeaderTimeout: 5 * time.Second,
	}

	errCh := make(chan error, 2)
	activeServers := 1

	go func() {
		log.Info("http server listening", "addr", httpAddr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("http server: %w", err)
			return
		}
		errCh <- nil
	}()

	if grpcServer != nil && grpcAddr != "" {
		lis, err := net.Listen("tcp", grpcAddr)
		if err != nil {
			_ = srv.Close()
			return fmt.Errorf("listen grpc %s: %w", grpcAddr, err)
		}
		activeServers++
		go func() {
			log.Info("grpc server listening", "addr", grpcAddr)
			if err := grpcServer.Serve(lis); err != nil {
				errCh <- fmt.Errorf("grpc server: %w", err)
				return
			}
			errCh <- nil
		}()
	}

	select {
	case err := <-errCh:
		if err != nil {
			if probe != nil {
				probe.SetReady(false)
			}
			shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
			defer cancel()
			_ = srv.Shutdown(shutdownCtx)
			if grpcServer != nil {
				grpcServer.Stop()
			}
			return err
		}
		return nil
	case <-sigCtx.Done():
		if probe != nil {
			probe.SetReady(false)
		}
		log.Info("graceful shutdown started")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()

		var firstErr error
		if err := srv.Shutdown(shutdownCtx); err != nil {
			firstErr = err
		}
		if grpcServer != nil {
			done := make(chan struct{})
			go func() {
				grpcServer.GracefulStop()
				close(done)
			}()
			select {
			case <-done:
			case <-shutdownCtx.Done():
				grpcServer.Stop()
			}
		}

		for i := 0; i < activeServers; i++ {
			if err := <-errCh; err != nil && firstErr == nil {
				firstErr = err
			}
		}
		return firstErr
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

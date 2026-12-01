// Package logger provides structured JSON logging with correlation metadata for TICKR Go services.
package logger

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
)

type ctxKey string

const (
	correlationIDKey ctxKey = "correlation_id"
	causationIDKey   ctxKey = "causation_id"
	requestIDKey     ctxKey = "request_id"
)

// New creates a structured JSON slog.Logger bound to a service name and level.
func New(serviceName, level string, out io.Writer) *slog.Logger {
	if out == nil {
		out = os.Stdout
	}
	opts := &slog.HandlerOptions{
		Level: parseLevel(level),
	}
	handler := slog.NewJSONHandler(out, opts).WithAttrs([]slog.Attr{
		slog.String("service", serviceName),
	})
	return slog.New(handler)
}

// WithCorrelationID stores a request or event correlation ID on the context.
func WithCorrelationID(ctx context.Context, correlationID string) context.Context {
	return context.WithValue(ctx, correlationIDKey, correlationID)
}

// CorrelationID retrieves the correlation ID from ctx if present.
func CorrelationID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	cid, _ := ctx.Value(correlationIDKey).(string)
	return cid
}

// WithCausationID stores a causation ID on the context.
func WithCausationID(ctx context.Context, causationID string) context.Context {
	return context.WithValue(ctx, causationIDKey, causationID)
}

// WithRequestID stores an HTTP/gRPC request ID on the context.
func WithRequestID(ctx context.Context, requestID string) context.Context {
	return context.WithValue(ctx, requestIDKey, requestID)
}

// FromContext returns a logger enriched with correlation, causation, and request IDs found in ctx.
func FromContext(ctx context.Context, base *slog.Logger) *slog.Logger {
	if base == nil {
		base = slog.Default()
	}
	if ctx == nil {
		return base
	}
	attrs := make([]any, 0, 6)
	if cid, ok := ctx.Value(correlationIDKey).(string); ok && cid != "" {
		attrs = append(attrs, slog.String("correlation_id", cid))
	}
	if cause, ok := ctx.Value(causationIDKey).(string); ok && cause != "" {
		attrs = append(attrs, slog.String("causation_id", cause))
	}
	if rid, ok := ctx.Value(requestIDKey).(string); ok && rid != "" {
		attrs = append(attrs, slog.String("request_id", rid))
	}
	if len(attrs) == 0 {
		return base
	}
	return base.With(attrs...)
}

func parseLevel(level string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

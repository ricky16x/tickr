package config

import (
	"testing"
	"time"
)

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load("market-engine")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.ServiceName != "market-engine" {
		t.Fatalf("expected ServiceName market-engine, got %s", cfg.ServiceName)
	}
	if cfg.HTTPAddr != ":8080" || cfg.GRPCAddr != ":9090" {
		t.Fatalf("unexpected default addrs: http=%s grpc=%s", cfg.HTTPAddr, cfg.GRPCAddr)
	}
	if cfg.ShutdownTimeout != 10*time.Second {
		t.Fatalf("expected 10s shutdown timeout, got %v", cfg.ShutdownTimeout)
	}
	if cfg.PostgresMaxConns != 16 || cfg.PostgresMinConns != 2 {
		t.Fatalf("unexpected postgres pool defaults: max=%d min=%d", cfg.PostgresMaxConns, cfg.PostgresMinConns)
	}
}

func TestLoadEnvOverrides(t *testing.T) {
	t.Setenv("TICKR_ENV", "test")
	t.Setenv("TICKR_LOG_LEVEL", "DEBUG")
	t.Setenv("TICKR_SHUTDOWN_TIMEOUT", "5s")
	t.Setenv("KAFKA_BROKERS", "kafka-1:9092, kafka-2:9092")
	t.Setenv("POSTGRES_MAX_CONNS", "32")
	t.Setenv("POSTGRES_MIN_CONNS", "4")
	t.Setenv("OTEL_ENABLED", "true")

	cfg, err := Load("order-service")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Environment != "test" || cfg.LogLevel != "debug" || !cfg.OTelEnabled {
		t.Fatalf("unexpected env/log/otel settings: %+v", cfg)
	}
	if cfg.ShutdownTimeout != 5*time.Second {
		t.Fatalf("expected 5s timeout, got %v", cfg.ShutdownTimeout)
	}
	if len(cfg.KafkaBrokers) != 2 || cfg.KafkaBrokers[1] != "kafka-2:9092" {
		t.Fatalf("unexpected kafka brokers: %v", cfg.KafkaBrokers)
	}
	if cfg.PostgresMaxConns != 32 || cfg.PostgresMinConns != 4 {
		t.Fatalf("unexpected pool overrides: max=%d min=%d", cfg.PostgresMaxConns, cfg.PostgresMinConns)
	}
}

func TestLoadValidationErrors(t *testing.T) {
	if _, err := Load(""); err == nil {
		t.Fatal("expected error for empty service name")
	}

	t.Setenv("TICKR_LOG_LEVEL", "verbose")
	if _, err := Load("ledger-service"); err == nil {
		t.Fatal("expected error for unsupported log level")
	}

	t.Setenv("TICKR_LOG_LEVEL", "info")
	t.Setenv("POSTGRES_MIN_CONNS", "20")
	t.Setenv("POSTGRES_MAX_CONNS", "10")
	if _, err := Load("ledger-service"); err == nil {
		t.Fatal("expected error when min conns > max conns")
	}
}

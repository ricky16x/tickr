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
	if cfg.HTTPAddr != ":8080" {
		t.Fatalf("expected default HTTPAddr :8080, got %s", cfg.HTTPAddr)
	}
	if cfg.ShutdownTimeout != 10*time.Second {
		t.Fatalf("expected 10s shutdown timeout, got %v", cfg.ShutdownTimeout)
	}
}

func TestLoadEnvOverrides(t *testing.T) {
	t.Setenv("TICKR_ENV", "test")
	t.Setenv("TICKR_LOG_LEVEL", "DEBUG")
	t.Setenv("TICKR_SHUTDOWN_TIMEOUT", "5s")
	t.Setenv("KAFKA_BROKERS", "kafka-1:9092, kafka-2:9092")

	cfg, err := Load("order-service")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Environment != "test" || cfg.LogLevel != "debug" {
		t.Fatalf("unexpected env/log level: %+v", cfg)
	}
	if cfg.ShutdownTimeout != 5*time.Second {
		t.Fatalf("expected 5s timeout, got %v", cfg.ShutdownTimeout)
	}
	if len(cfg.KafkaBrokers) != 2 || cfg.KafkaBrokers[1] != "kafka-2:9092" {
		t.Fatalf("unexpected kafka brokers: %v", cfg.KafkaBrokers)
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
}

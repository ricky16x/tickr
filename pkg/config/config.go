// Package config provides shared environment-based configuration loading for TICKR Go services.
package config

import (
	"fmt"
	"os"
	"strings"
	"time"
)

// Config holds common runtime configuration shared across TICKR services.
type Config struct {
	ServiceName     string
	Environment     string
	HTTPAddr        string
	GRPCAddr        string
	LogLevel        string
	ShutdownTimeout time.Duration
	PostgresDSN     string
	MongoURI        string
	RedisAddr       string
	KafkaBrokers    []string
	RabbitMQURL     string
}

// Load reads configuration for the given service name from environment variables with safe local defaults.
func Load(serviceName string) (Config, error) {
	if strings.TrimSpace(serviceName) == "" {
		return Config{}, fmt.Errorf("service name must not be empty")
	}

	shutdownTimeout, err := parseDurationEnv("TICKR_SHUTDOWN_TIMEOUT", 10*time.Second)
	if err != nil {
		return Config{}, err
	}

	cfg := Config{
		ServiceName:     serviceName,
		Environment:     getEnv("TICKR_ENV", "development"),
		HTTPAddr:        getEnv("TICKR_HTTP_ADDR", ":8080"),
		GRPCAddr:        getEnv("TICKR_GRPC_ADDR", ":9090"),
		LogLevel:        strings.ToLower(getEnv("TICKR_LOG_LEVEL", "info")),
		ShutdownTimeout: shutdownTimeout,
		PostgresDSN:     getEnv("POSTGRES_DSN", ""),
		MongoURI:        getEnv("MONGO_URI", ""),
		RedisAddr:       getEnv("REDIS_ADDR", "localhost:6379"),
		KafkaBrokers:    parseCSVEnv("KAFKA_BROKERS", []string{"localhost:9092"}),
		RabbitMQURL:     getEnv("RABBITMQ_URL", ""),
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Validate checks basic invariants on loaded configuration values.
func (c Config) Validate() error {
	if strings.TrimSpace(c.ServiceName) == "" {
		return fmt.Errorf("service name is required")
	}
	if strings.TrimSpace(c.HTTPAddr) == "" {
		return fmt.Errorf("http address is required")
	}
	if c.ShutdownTimeout <= 0 {
		return fmt.Errorf("shutdown timeout must be positive")
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("unsupported log level %q", c.LogLevel)
	}
	return nil
}

func getEnv(key, fallback string) string {
	if val, ok := os.LookupEnv(key); ok && strings.TrimSpace(val) != "" {
		return strings.TrimSpace(val)
	}
	return fallback
}

func parseDurationEnv(key string, fallback time.Duration) (time.Duration, error) {
	raw, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil {
		return 0, fmt.Errorf("invalid duration for %s: %w", key, err)
	}
	return d, nil
}

func parseCSVEnv(key string, fallback []string) []string {
	raw, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return fallback
	}
	return out
}

// Package config provides shared environment-based configuration loading for TICKR Go services.
package config

import (
	"fmt"
	"os"
	"strconv"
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

	// PostgreSQL
	PostgresDSN             string
	PostgresMaxConns        int32
	PostgresMinConns        int32
	PostgresConnMaxLifetime time.Duration

	// MongoDB
	MongoURI      string
	MongoDatabase string

	// Redis
	RedisAddr     string
	RedisPassword string
	RedisDB       int

	// Kafka
	KafkaBrokers  []string
	KafkaGroupID  string
	KafkaClientID string

	// RabbitMQ
	RabbitMQURL      string
	RabbitMQPrefetch int

	// Observability
	OTelEnabled  bool
	OTelEndpoint string
	MetricsPath  string

	// Security / Service Endpoints
	AdminJWTSecret        string
	AdminAPIKey           string
	InstrumentServiceAddr string
	MarketEngineGRPCAddr  string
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
	pgLifetime, err := parseDurationEnv("POSTGRES_CONN_MAX_LIFETIME", 30*time.Minute)
	if err != nil {
		return Config{}, err
	}
	maxConns, err := parseInt32Env("POSTGRES_MAX_CONNS", 16)
	if err != nil {
		return Config{}, err
	}
	minConns, err := parseInt32Env("POSTGRES_MIN_CONNS", 2)
	if err != nil {
		return Config{}, err
	}
	redisDB, err := parseIntEnv("REDIS_DB", 0)
	if err != nil {
		return Config{}, err
	}
	rmqPrefetch, err := parseIntEnv("RABBITMQ_PREFETCH", 16)
	if err != nil {
		return Config{}, err
	}
	otelEnabled, err := parseBoolEnv("OTEL_ENABLED", false)
	if err != nil {
		return Config{}, err
	}

	cfg := Config{
		ServiceName:             serviceName,
		Environment:             getEnv("TICKR_ENV", "development"),
		HTTPAddr:                getEnv("TICKR_HTTP_ADDR", ":8080"),
		GRPCAddr:                getEnv("TICKR_GRPC_ADDR", ":9090"),
		LogLevel:                strings.ToLower(getEnv("TICKR_LOG_LEVEL", "info")),
		ShutdownTimeout:         shutdownTimeout,
		PostgresDSN:             getEnv("POSTGRES_DSN", ""),
		PostgresMaxConns:        maxConns,
		PostgresMinConns:        minConns,
		PostgresConnMaxLifetime: pgLifetime,
		MongoURI:                getEnv("MONGO_URI", ""),
		MongoDatabase:           getEnv("MONGO_DATABASE", "tickr_analytics"),
		RedisAddr:               getEnv("REDIS_ADDR", "localhost:6379"),
		RedisPassword:           getEnv("REDIS_PASSWORD", ""),
		RedisDB:                 redisDB,
		KafkaBrokers:            parseCSVEnv("KAFKA_BROKERS", []string{"localhost:9092"}),
		KafkaGroupID:            getEnv("KAFKA_GROUP_ID", serviceName),
		KafkaClientID:           getEnv("KAFKA_CLIENT_ID", serviceName),
		RabbitMQURL:             getEnv("RABBITMQ_URL", ""),
		RabbitMQPrefetch:        rmqPrefetch,
		OTelEnabled:             otelEnabled,
		OTelEndpoint:            getEnv("OTEL_EXPORTER_OTLP_ENDPOINT", "localhost:4318"),
		MetricsPath:             getEnv("TICKR_METRICS_PATH", "/metrics"),
		AdminJWTSecret:          getEnv("ADMIN_JWT_SECRET", ""),
		AdminAPIKey:             getEnv("ADMIN_API_KEY", ""),
		InstrumentServiceAddr:   getEnv("INSTRUMENT_SERVICE_GRPC_ADDR", "localhost:9081"),
		MarketEngineGRPCAddr:    getEnv("MARKET_ENGINE_GRPC_ADDR", "localhost:9082"),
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
	if c.PostgresMaxConns <= 0 {
		return fmt.Errorf("postgres max conns must be positive")
	}
	if c.PostgresMinConns < 0 || c.PostgresMinConns > c.PostgresMaxConns {
		return fmt.Errorf("postgres min conns must be between 0 and max conns")
	}
	if c.RedisDB < 0 {
		return fmt.Errorf("redis db must be non-negative")
	}
	if c.RabbitMQPrefetch <= 0 {
		return fmt.Errorf("rabbitmq prefetch must be positive")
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

func parseIntEnv(key string, fallback int) (int, error) {
	raw, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return 0, fmt.Errorf("invalid integer for %s: %w", key, err)
	}
	return v, nil
}

func parseInt32Env(key string, fallback int32) (int32, error) {
	v, err := parseIntEnv(key, int(fallback))
	if err != nil {
		return 0, err
	}
	return int32(v), nil
}

func parseBoolEnv(key string, fallback bool) (bool, error) {
	raw, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	v, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return false, fmt.Errorf("invalid bool for %s: %w", key, err)
	}
	return v, nil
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

package main

import (
	"context"
	"os"
	"strconv"
	"time"

	"tickr/apps/trading-platform/user-service/internal/auth"
	"tickr/apps/trading-platform/user-service/internal/server"
	"tickr/apps/trading-platform/user-service/internal/store"
	pkgauth "tickr/pkg/auth"
	"tickr/pkg/config"
	"tickr/pkg/database"
	"tickr/pkg/health"
	"tickr/pkg/logger"
	"tickr/pkg/metrics"
	pkgredis "tickr/pkg/redis"
	"tickr/pkg/tracing"
	ledgerv1 "tickr/shared/gen/go/ledger/v1"
	userv1 "tickr/shared/gen/go/user/v1"
	"google.golang.org/grpc"
)

const serviceName = "user-service"

func main() {
	os.Exit(run())
}

func run() int {
	cfg, err := config.Load(serviceName)
	if err != nil {
		return 1
	}
	if v := os.Getenv("USER_HTTP_ADDR"); v != "" {
		cfg.HTTPAddr = v
	} else if cfg.HTTPAddr == ":8080" {
		cfg.HTTPAddr = ":8085"
	}
	if v := os.Getenv("USER_GRPC_LISTEN_ADDR"); v != "" {
		cfg.GRPCAddr = v
	} else if cfg.GRPCAddr == ":9090" {
		cfg.GRPCAddr = ":9085"
	}
	if v := os.Getenv("USER_POSTGRES_DSN"); v != "" {
		cfg.PostgresDSN = v
	} else if v := os.Getenv("TRADING_POSTGRES_DSN"); v != "" {
		cfg.PostgresDSN = v
	} else if cfg.PostgresDSN == "" {
		cfg.PostgresDSN = "postgres://tickr:tickr_dev_password@localhost:5432/tickr_trading?sslmode=disable"
	}

	log := logger.New(cfg.ServiceName, cfg.LogLevel, os.Stdout)
	ctx := context.Background()

	shutdownTracer, err := tracing.Init(ctx, tracing.Options{
		ServiceName:  cfg.ServiceName,
		Environment:  cfg.Environment,
		Enabled:      cfg.OTelEnabled,
		OTLPEndpoint: cfg.OTelEndpoint,
	})
	if err != nil {
		log.Error("failed to initialize tracer", "error", err)
		return 1
	}
	defer func() { _ = shutdownTracer(context.Background()) }()

	jwtSecret := os.Getenv("JWT_SECRET")
	if jwtSecret == "" {
		jwtSecret = "tickr-dev-jwt-secret-change-in-production-2026"
		log.Warn("JWT_SECRET not set; using development fallback secret")
	}
	if err := config.CheckSecret(cfg.Environment, "JWT_SECRET", jwtSecret); err != nil {
		log.Error("insecure configuration", "error", err)
		return 1
	}
	accessTTL := envDuration("JWT_ACCESS_TTL", 2*time.Minute)
	refreshTTL := envDuration("JWT_REFRESH_TTL", 7*24*time.Hour)
	tokens, err := pkgauth.NewTokenManager(jwtSecret, accessTTL)
	if err != nil {
		log.Error("failed to initialize token manager", "error", err)
		return 1
	}

	pool, err := database.NewPostgresPool(ctx, database.PostgresConfig{
		DSN:             cfg.PostgresDSN,
		MaxConns:        cfg.PostgresMaxConns,
		MinConns:        cfg.PostgresMinConns,
		ConnMaxLifetime: cfg.PostgresConnMaxLifetime,
	})
	if err != nil {
		log.Error("failed to connect postgres", "error", err)
		return 1
	}
	defer pool.Close()

	var redisClient *pkgredis.Client
	if cfg.RedisAddr != "" {
		rc, rErr := pkgredis.NewClient(ctx, pkgredis.Config{
			Addr:     cfg.RedisAddr,
			Password: cfg.RedisPassword,
			DB:       cfg.RedisDB,
		})
		if rErr != nil {
			log.Warn("redis unavailable; using in-memory auth rate limit fallback", "error", rErr)
		} else {
			redisClient = rc
			defer func() { _ = redisClient.Close() }()
		}
	}

	ledgerAddr := os.Getenv("LEDGER_GRPC_ADDR")
	if ledgerAddr == "" {
		ledgerAddr = "localhost:9086"
	}
	grpcClientOpts, err := pkgauth.InternalClientOptions(cfg.Environment)
	if err != nil {
		log.Error("failed to configure internal gRPC client auth", "error", err)
		return 1
	}
	ledgerConn, err := grpc.NewClient(ledgerAddr, grpcClientOpts...)
	if err != nil {
		log.Error("failed to configure ledger gRPC client", "addr", ledgerAddr, "error", err)
		return 1
	}
	defer func() { _ = ledgerConn.Close() }()

	probe := health.NewProbe(cfg.ServiceName)
	probe.RegisterCheck("postgres", func(c context.Context) error {
		return database.PingPostgres(c, pool)
	})

	reg := metrics.NewRegistry(cfg.ServiceName)
	st := store.NewPostgresUserStore(pool)
	limiter := auth.NewRateLimiter(redisClient)
	provisioner := &server.GRPCLedgerProvisioner{
		Client:          ledgerv1.NewLedgerServiceClient(ledgerConn),
		InitialINRMinor: envInt64("INITIAL_FUNDING_INR_MINOR", 10000000),
		InitialUSDMinor: envInt64("INITIAL_FUNDING_USD_MINOR", 1000000),
	}

	httpHandler := server.NewHTTPHandler(server.Config{
		Store:          st,
		Tokens:         tokens,
		Limiter:        limiter,
		Provisioner:    provisioner,
		RefreshTTL:     refreshTTL,
		LoginRateLimit: envInt64("AUTH_RATE_LIMIT", 20),
		Logger:         log,
		Probe:          probe,
		Metrics:        reg,
	})

	grpcSrvOpts, err := pkgauth.InternalServerOptions(cfg.Environment)
	if err != nil {
		log.Error("failed to configure internal gRPC server auth", "error", err)
		return 1
	}
	grpcSrv := grpc.NewServer(grpcSrvOpts...)
	userv1.RegisterUserServiceServer(grpcSrv, server.NewGRPCServer(st, tokens))

	if err := health.ServeHTTPAndGRPC(
		ctx,
		cfg.HTTPAddr,
		reg.HTTPMiddleware(httpHandler),
		cfg.GRPCAddr,
		grpcSrv,
		probe,
		cfg.ShutdownTimeout,
		log,
	); err != nil {
		log.Error("user-service exited with error", "error", err)
		return 1
	}
	return 0
}

func envDuration(key string, fallback time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return fallback
}

func envInt64(key string, fallback int64) int64 {
	if v := os.Getenv(key); v != "" {
		if parsed, err := strconv.ParseInt(v, 10, 64); err == nil && parsed >= 0 {
			return parsed
		}
	}
	return fallback
}

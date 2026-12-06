package main

import (
	"context"
	"os"

	"tickr/apps/market-simulation/instrument-service/internal/server"
	"tickr/apps/market-simulation/instrument-service/internal/store"
	pkgauth "tickr/pkg/auth"
	"tickr/pkg/config"
	"tickr/pkg/database"
	"tickr/pkg/health"
	"tickr/pkg/logger"
	"tickr/pkg/metrics"
	"tickr/pkg/tracing"
	marketv1 "tickr/shared/gen/go/market/v1"
	"google.golang.org/grpc"
)

const serviceName = "instrument-service"

func main() {
	os.Exit(run())
}

func run() int {
	cfg, err := config.Load(serviceName)
	if err != nil {
		return 1
	}
	if cfg.HTTPAddr == ":8080" {
		cfg.HTTPAddr = ":8081"
	}
	if cfg.GRPCAddr == ":9090" {
		cfg.GRPCAddr = ":9081"
	}
	if cfg.PostgresDSN == "" {
		cfg.PostgresDSN = "postgres://tickr:tickr_dev_password@localhost:5432/tickr_market_sim?sslmode=disable"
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

	probe := health.NewProbe(cfg.ServiceName)
	probe.RegisterCheck("postgres", func(c context.Context) error {
		return database.PingPostgres(c, pool)
	})

	reg := metrics.NewRegistry(cfg.ServiceName)
	mux := probe.Handler()
	mux.Handle("GET /metrics", reg.Handler())

	repo := store.NewPostgresRepository(pool)
	grpcSrvOpts, err := pkgauth.InternalServerOptions(cfg.Environment)
	if err != nil {
		log.Error("failed to configure internal gRPC server auth", "error", err)
		return 1
	}
	grpcSrv := grpc.NewServer(grpcSrvOpts...)
	marketv1.RegisterInstrumentServiceServer(grpcSrv, server.NewInstrumentGRPCServer(repo))

	if err := health.ServeHTTPAndGRPC(
		ctx,
		cfg.HTTPAddr,
		reg.HTTPMiddleware(mux),
		cfg.GRPCAddr,
		grpcSrv,
		probe,
		cfg.ShutdownTimeout,
		log,
	); err != nil {
		log.Error("instrument-service exited with error", "error", err)
		return 1
	}
	return 0
}

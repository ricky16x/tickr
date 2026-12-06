package main

import (
	"context"
	"net/http"
	"os"

	"tickr/apps/market-simulation/market-admin-service/internal/auth"
	"tickr/apps/market-simulation/market-admin-service/internal/server"
	pkgauth "tickr/pkg/auth"
	"tickr/pkg/config"
	"tickr/pkg/health"
	"tickr/pkg/logger"
	"tickr/pkg/metrics"
	"tickr/pkg/tracing"
	marketv1 "tickr/shared/gen/go/market/v1"
	"google.golang.org/grpc"
)

const serviceName = "market-admin-service"

func main() {
	os.Exit(run())
}

func run() int {
	cfg, err := config.Load(serviceName)
	if err != nil {
		return 1
	}
	if cfg.HTTPAddr == ":8080" {
		cfg.HTTPAddr = ":8084"
	}
	if cfg.GRPCAddr == ":9090" {
		cfg.GRPCAddr = ":9084"
	}

	log := logger.New(cfg.ServiceName, cfg.LogLevel, os.Stdout)
	for name, v := range map[string]string{"ADMIN_API_KEY": cfg.AdminAPIKey, "ADMIN_JWT_SECRET": cfg.AdminJWTSecret} {
		if v == "" {
			continue // unset credentials keep the service fail-closed (503), see internal/auth
		}
		if err := config.CheckSecret(cfg.Environment, name, v); err != nil {
			log.Error("insecure configuration", "error", err)
			return 1
		}
	}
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

	grpcClientOpts, err := pkgauth.InternalClientOptions(cfg.Environment)
	if err != nil {
		log.Error("failed to configure internal gRPC client auth", "error", err)
		return 1
	}
	engineConn, err := grpc.NewClient(cfg.MarketEngineGRPCAddr, grpcClientOpts...)
	if err != nil {
		log.Error("failed creating market-engine grpc client", "error", err)
		return 1
	}
	defer func() { _ = engineConn.Close() }()

	instConn, err := grpc.NewClient(cfg.InstrumentServiceAddr, grpcClientOpts...)
	if err != nil {
		log.Error("failed creating instrument-service grpc client", "error", err)
		return 1
	}
	defer func() { _ = instConn.Close() }()

	probe := health.NewProbe(cfg.ServiceName)
	reg := metrics.NewRegistry(cfg.ServiceName)

	mux := http.NewServeMux()
	mux.Handle("GET /healthz", probe.Handler())
	mux.Handle("GET /readyz", probe.Handler())
	mux.Handle("GET /metrics", reg.Handler())

	adminHandler := server.NewAdminHandler(
		marketv1.NewMarketControlServiceClient(engineConn),
		marketv1.NewInstrumentServiceClient(instConn),
	)
	adminHandler.RegisterRoutes(mux, auth.Middleware(auth.Config{
		JWTSecret: cfg.AdminJWTSecret,
		APIKey:    cfg.AdminAPIKey,
	}))

	if err := health.ServeWithGracefulShutdown(
		ctx,
		cfg.HTTPAddr,
		reg.HTTPMiddleware(mux),
		probe,
		cfg.ShutdownTimeout,
		log,
	); err != nil {
		log.Error("market-admin-service exited with error", "error", err)
		return 1
	}
	return 0
}

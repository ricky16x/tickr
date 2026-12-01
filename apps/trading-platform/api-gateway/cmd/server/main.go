package main

import (
	"context"
	"os"
	"sync"

	"tickr/apps/trading-platform/api-gateway/internal/server"
	"tickr/apps/trading-platform/api-gateway/internal/ws"
	pkgauth "tickr/pkg/auth"
	"tickr/pkg/config"
	"tickr/pkg/health"
	"tickr/pkg/logger"
	"tickr/pkg/metrics"
	"tickr/pkg/tracing"
	ledgerv1 "tickr/shared/gen/go/ledger/v1"
	marketv1 "tickr/shared/gen/go/market/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

const serviceName = "api-gateway"

func main() {
	os.Exit(run())
}

func run() int {
	cfg, err := config.Load(serviceName)
	if err != nil {
		return 1
	}
	if v := os.Getenv("GATEWAY_HTTP_ADDR"); v != "" {
		cfg.HTTPAddr = v
	}

	log := logger.New(cfg.ServiceName, cfg.LogLevel, os.Stdout)
	rootCtx, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()

	shutdownTracer, err := tracing.Init(rootCtx, tracing.Options{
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

	jwtSecret := envOrDefault("JWT_SECRET", "")
	if jwtSecret == "" {
		jwtSecret = "tickr-dev-jwt-secret-change-in-production-2026"
		log.Warn("JWT_SECRET not set; using development fallback secret")
	}
	tokens, err := pkgauth.NewTokenManager(jwtSecret, 0)
	if err != nil {
		log.Error("failed to initialize token manager", "error", err)
		return 1
	}

	marketDataGRPC := envOrDefault("MARKET_DATA_GRPC_ADDR", "localhost:9083")
	marketDataHTTP := envOrDefault("MARKET_DATA_HTTP_URL", "http://127.0.0.1:8083")
	userServiceHTTP := envOrDefault("USER_SERVICE_HTTP_URL", "http://127.0.0.1:8085")
	ledgerGRPC := envOrDefault("LEDGER_GRPC_ADDR", "localhost:9086")

	mdConn, err := grpc.NewClient(marketDataGRPC, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Error("failed creating market-data-api grpc client", "error", err)
		return 1
	}
	defer func() { _ = mdConn.Close() }()

	ledgerConn, err := grpc.NewClient(ledgerGRPC, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Error("failed creating ledger-service grpc client", "error", err)
		return 1
	}
	defer func() { _ = ledgerConn.Close() }()

	hub := ws.NewHub(ws.HubConfig{}, log)
	defer hub.CloseAll()

	var relayWG sync.WaitGroup
	relayWG.Add(1)
	go func() {
		defer relayWG.Done()
		hub.RelayFromMarketStream(rootCtx, marketv1.NewMarketDataServiceClient(mdConn))
	}()

	probe := health.NewProbe(cfg.ServiceName)
	reg := metrics.NewRegistry(cfg.ServiceName)

	handler := server.NewGatewayHandler(server.GatewayConfig{
		MarketDataHTTPURL:  marketDataHTTP,
		UserServiceHTTPURL: userServiceHTTP,
		LedgerClient:       ledgerv1.NewLedgerServiceClient(ledgerConn),
		Tokens:             tokens,
		Hub:                hub,
		Probe:              probe,
		Metrics:            reg,
	})

	exitCode := 0
	if err := health.ServeWithGracefulShutdown(
		rootCtx,
		cfg.HTTPAddr,
		reg.HTTPMiddleware(handler),
		probe,
		cfg.ShutdownTimeout,
		log,
	); err != nil {
		log.Error("api-gateway exited with error", "error", err)
		exitCode = 1
	}

	hub.CloseAll()
	rootCancel()
	relayWG.Wait()
	return exitCode
}

func envOrDefault(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

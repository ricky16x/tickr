package main

import (
	"context"
	"os"
	"strings"
	"sync"

	"tickr/apps/trading-platform/api-gateway/internal/server"
	"tickr/apps/trading-platform/api-gateway/internal/ws"
	pkgauth "tickr/pkg/auth"
	"tickr/pkg/config"
	"tickr/pkg/health"
	"tickr/pkg/kafka"
	"tickr/pkg/logger"
	"tickr/pkg/metrics"
	"tickr/pkg/tracing"
	"tickr/pkg/events"
	ledgerv1 "tickr/shared/gen/go/ledger/v1"
	marketv1 "tickr/shared/gen/go/market/v1"
	matchingv1 "tickr/shared/gen/go/matching/v1"
	"google.golang.org/grpc"
	"encoding/json"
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
	if err := config.CheckSecret(cfg.Environment, "JWT_SECRET", jwtSecret); err != nil {
		log.Error("insecure configuration", "error", err)
		return 1
	}
	tokens, err := pkgauth.NewTokenManager(jwtSecret, 0)
	if err != nil {
		log.Error("failed to initialize token manager", "error", err)
		return 1
	}

	marketDataGRPC := envOrDefault("MARKET_DATA_GRPC_ADDR", "localhost:9083")
	marketDataHTTP := envOrDefault("MARKET_DATA_HTTP_URL", "http://127.0.0.1:8083")
	userServiceHTTP := envOrDefault("USER_SERVICE_HTTP_URL", "http://127.0.0.1:8085")
	orderServiceHTTP := envOrDefault("ORDER_SERVICE_HTTP_URL", "http://127.0.0.1:8087")
	portfolioServiceHTTP := envOrDefault("PORTFOLIO_SERVICE_HTTP_URL", "http://127.0.0.1:8089")
	notifServiceHTTP := envOrDefault("NOTIFICATION_SERVICE_HTTP_URL", "http://127.0.0.1:8090")
	analyticsServiceHTTP := envOrDefault("ANALYTICS_SERVICE_HTTP_URL", "http://127.0.0.1:8091")
	ledgerGRPC := envOrDefault("LEDGER_GRPC_ADDR", "localhost:9086")
	matchingGRPC := envOrDefault("MATCHING_GRPC_ADDR", "localhost:9088")

	grpcClientOpts, err := pkgauth.InternalClientOptions(cfg.Environment)
	if err != nil {
		log.Error("failed configuring internal gRPC client auth", "error", err)
		return 1
	}
	mdConn, err := grpc.NewClient(marketDataGRPC, grpcClientOpts...)
	if err != nil {
		log.Error("failed creating market-data-api grpc client", "error", err)
		return 1
	}
	defer func() { _ = mdConn.Close() }()

	ledgerConn, err := grpc.NewClient(ledgerGRPC, grpcClientOpts...)
	if err != nil {
		log.Error("failed creating ledger-service grpc client", "error", err)
		return 1
	}
	defer func() { _ = ledgerConn.Close() }()

	matchingConn, err := grpc.NewClient(matchingGRPC, grpcClientOpts...)
	if err != nil {
		log.Error("failed creating matching-engine grpc client", "error", err)
		return 1
	}
	defer func() { _ = matchingConn.Close() }()

	var allowedOrigins []string
	if v := strings.TrimSpace(os.Getenv("WS_ALLOWED_ORIGINS")); v != "" {
		for _, orig := range strings.Split(v, ",") {
			if s := strings.TrimSpace(orig); s != "" {
				allowedOrigins = append(allowedOrigins, s)
			}
		}
	}
	hub := ws.NewHub(ws.HubConfig{AllowedOrigins: allowedOrigins}, log)
	defer hub.CloseAll()

	var relayWG sync.WaitGroup
	relayWG.Go(func() {
		hub.RelayFromMarketStream(rootCtx, marketv1.NewMarketDataServiceClient(mdConn))
	})

	if len(cfg.KafkaBrokers) > 0 {
		kc, kErr := kafka.NewConsumer(kafka.ConsumerConfig{
			Brokers:  cfg.KafkaBrokers,
			GroupID:  "api-gateway-orders-v1",
			ClientID: serviceName,
			Topics: []string{
				"trading.orders.accepted",
				"trading.orders.updated",
				"trading.orders.cancelled",
				"trading.positions.updated",
				"trading.account.updated",
				"trading.risk.alerts",
				"trading.trades.executed",
			},
			Workers: 4,
		}, log)
		if kErr == nil {
			relayWG.Go(func() {
				_ = kc.Run(rootCtx, func(_ context.Context, topic, _ string, env events.Envelope) error {
					var p struct {
						UserID       string `json:"user_id"`
						BuyerUserID  string `json:"buyer_user_id"`
						SellerUserID string `json:"seller_user_id"`
						InstrumentID string `json:"instrument_id"`
					}
					var data any
					if err := json.Unmarshal(env.Payload, &p); err != nil {
						return nil
					}
					_ = json.Unmarshal(env.Payload, &data)
					wsEv := ws.Event{
						Type:         topic,
						Version:      ws.ProtocolVersion,
						EventID:      env.EventID,
						InstrumentID: p.InstrumentID,
						Timestamp:    env.EventTimestamp,
						Data:         data,
					}
					sent := make(map[string]struct{}, 3)
					for _, uid := range []string{p.UserID, p.BuyerUserID, p.SellerUserID} {
						if uid == "" {
							continue
						}
						if _, ok := sent[uid]; ok {
							continue
						}
						sent[uid] = struct{}{}
						hub.BroadcastToUser(uid, wsEv)
					}
					return nil
				})
			})
		}
	}

	probe := health.NewProbe(cfg.ServiceName)
	reg := metrics.NewRegistry(cfg.ServiceName)

	handler := server.NewGatewayHandler(server.GatewayConfig{
		MarketDataHTTPURL:          marketDataHTTP,
		UserServiceHTTPURL:         userServiceHTTP,
		OrderServiceHTTPURL:        orderServiceHTTP,
		PortfolioServiceHTTPURL:    portfolioServiceHTTP,
		NotificationServiceHTTPURL: notifServiceHTTP,
		AnalyticsServiceHTTPURL:    analyticsServiceHTTP,
		LedgerClient:               ledgerv1.NewLedgerServiceClient(ledgerConn),
		MatchingClient:      matchingv1.NewMatchingServiceClient(matchingConn),
		Tokens:              tokens,
		Hub:                 hub,
		Probe:               probe,
		Metrics:             reg,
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

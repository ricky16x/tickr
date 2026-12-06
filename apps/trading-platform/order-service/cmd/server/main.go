package main

import (
	"context"
	"os"
	"strconv"
	"sync"
	"time"

	"tickr/apps/trading-platform/order-service/internal/risk"
	"tickr/apps/trading-platform/order-service/internal/server"
	"tickr/apps/trading-platform/order-service/internal/service"
	"tickr/apps/trading-platform/order-service/internal/store"
	pkgauth "tickr/pkg/auth"
	"tickr/pkg/config"
	"tickr/pkg/database"
	"tickr/pkg/health"
	"tickr/pkg/kafka"
	"tickr/pkg/logger"
	"tickr/pkg/metrics"
	"tickr/pkg/tracing"
	ledgerv1 "tickr/shared/gen/go/ledger/v1"
	marketv1 "tickr/shared/gen/go/market/v1"
	matchingv1 "tickr/shared/gen/go/matching/v1"
	orderv1 "tickr/shared/gen/go/order/v1"
	portfoliov1 "tickr/shared/gen/go/portfolio/v1"
	"google.golang.org/grpc"
)

const serviceName = "order-service"

func main() {
	os.Exit(run())
}

func run() int {
	cfg, err := config.Load(serviceName)
	if err != nil {
		return 1
	}
	if v := os.Getenv("ORDER_HTTP_ADDR"); v != "" {
		cfg.HTTPAddr = v
	} else if cfg.HTTPAddr == ":8080" {
		cfg.HTTPAddr = ":8087"
	}
	if v := os.Getenv("ORDER_GRPC_LISTEN_ADDR"); v != "" {
		cfg.GRPCAddr = v
	} else if cfg.GRPCAddr == ":9090" {
		cfg.GRPCAddr = ":9087"
	}
	if v := os.Getenv("TRADING_POSTGRES_DSN"); v != "" {
		cfg.PostgresDSN = v
	} else {
		cfg.PostgresDSN = "postgres://tickr:tickr_dev_password@localhost:5432/tickr_trading?sslmode=disable"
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

	jwtSecret := os.Getenv("JWT_SECRET")
	if jwtSecret == "" {
		jwtSecret = "tickr-dev-jwt-secret-change-in-production-2026"
		log.Warn("JWT_SECRET not set; using development fallback secret")
	}
	if err := config.CheckSecret(cfg.Environment, "JWT_SECRET", jwtSecret); err != nil {
		log.Error("insecure configuration", "error", err)
		return 1
	}
	tokens, err := pkgauth.NewTokenManager(jwtSecret, 15*time.Minute)
	if err != nil {
		log.Error("failed to initialize token manager", "error", err)
		return 1
	}

	pool, err := database.NewPostgresPool(rootCtx, database.PostgresConfig{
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

	marketDataGRPC := envOrDefault("MARKET_DATA_GRPC_ADDR", "localhost:9083")
	ledgerGRPC := envOrDefault("LEDGER_GRPC_ADDR", "localhost:9086")
	matchingGRPC := envOrDefault("MATCHING_GRPC_ADDR", "localhost:9088")
	portfolioGRPC := envOrDefault("PORTFOLIO_GRPC_ADDR", "localhost:9089")

	grpcClientOpts, err := pkgauth.InternalClientOptions(cfg.Environment)
	if err != nil {
		log.Error("failed to configure internal gRPC client auth", "error", err)
		return 1
	}
	mdConn, err := grpc.NewClient(marketDataGRPC, grpcClientOpts...)
	if err != nil {
		log.Error("failed to configure market-data-api client", "error", err)
		return 1
	}
	defer func() { _ = mdConn.Close() }()

	ledgerConn, err := grpc.NewClient(ledgerGRPC, grpcClientOpts...)
	if err != nil {
		log.Error("failed to configure ledger-service client", "error", err)
		return 1
	}
	defer func() { _ = ledgerConn.Close() }()

	matchConn, err := grpc.NewClient(matchingGRPC, grpcClientOpts...)
	if err != nil {
		log.Error("failed to configure matching-engine client", "error", err)
		return 1
	}
	defer func() { _ = matchConn.Close() }()

	portfolioConn, err := grpc.NewClient(portfolioGRPC, grpcClientOpts...)
	if err != nil {
		log.Error("failed to configure portfolio-service client", "error", err)
		return 1
	}
	defer func() { _ = portfolioConn.Close() }()

	st := store.NewPostgresOrderStore(pool)
	mdClient := marketv1.NewMarketDataServiceClient(mdConn)
	ledgerClient := ledgerv1.NewLedgerServiceClient(ledgerConn)
	matchingClient := matchingv1.NewMatchingServiceClient(matchConn)
	secAdapter := &service.GRPCPortfolioSecurities{Client: portfoliov1.NewPortfolioServiceClient(portfolioConn)}

	policy := risk.DefaultPolicy()
	if os.Getenv("RISK_ALLOW_CLOSED_SESSION") == "true" {
		policy.AllowPreOpenSimulation = true
	}
	if maxQty, err := strconv.ParseInt(os.Getenv("RISK_MAX_ORDER_QTY"), 10, 64); err == nil && maxQty > 0 {
		policy.MaxOrderQuantity = maxQty
	}

	riskEngine := risk.NewEngine(
		policy,
		st,
		&service.GRPCMarketReader{Client: mdClient},
		&service.GRPCLedgerReader{Client: ledgerClient},
		secAdapter,
	)
	coord := service.NewCoordinator(st, riskEngine, ledgerClient, matchingClient, log).WithSecurities(secAdapter)

	var bgWG sync.WaitGroup
	bgWG.Go(func() {
		coord.RunReleaseSweeper(rootCtx, 2*time.Second)
	})
	if len(cfg.KafkaBrokers) > 0 {
		var dlqProd *kafka.Producer
		p, pErr := kafka.NewProducer(kafka.ProducerConfig{
			Brokers:  cfg.KafkaBrokers,
			ClientID: serviceName,
		})
		if pErr != nil {
			log.Warn("kafka producer unavailable; order_outbox will buffer until recovery", "error", pErr)
		} else {
			dlqProd = p
			defer p.Close()
			bgWG.Go(func() {
				st.RunOutboxRelay(rootCtx, p, 100*time.Millisecond, log)
			})
		}

		kc, cErr := kafka.NewConsumer(kafka.ConsumerConfig{
			Brokers:            cfg.KafkaBrokers,
			GroupID:            "order-service-exec-v1",
			ClientID:           serviceName,
			Topics:             []string{"trading.orders.updated", "trading.orders.cancelled"},
			Workers:            4,
			MaxRetries:         3,
			RetryBackoff:       100 * time.Millisecond,
			DeadLetterTopic:    "system.deadletter.events",
			DeadLetterProducer: dlqProd,
		}, log)
		if cErr != nil {
			log.Warn("kafka execution consumer unavailable at startup", "error", cErr)
		} else {
			bgWG.Go(func() {
				if err := kc.Run(rootCtx, coord.HandleMatchingKafkaEvent); err != nil {
					log.Error("order-service execution consumer exited", "error", err)
				}
			})
		}
	}

	probe := health.NewProbe(cfg.ServiceName)
	probe.RegisterCheck("postgres", func(c context.Context) error {
		return database.PingPostgres(c, pool)
	})

	reg := metrics.NewRegistry(cfg.ServiceName)
	httpHandler := server.NewHTTPHandler(server.Config{
		Coordinator: coord,
		Tokens:      tokens,
		Logger:      log,
		Probe:       probe,
		Metrics:     reg,
	})

	grpcSrvOpts, err := pkgauth.InternalServerOptions(cfg.Environment)
	if err != nil {
		log.Error("failed to configure internal gRPC server auth", "error", err)
		return 1
	}
	grpcSrv := grpc.NewServer(grpcSrvOpts...)
	orderv1.RegisterOrderServiceServer(grpcSrv, server.NewGRPCServer(coord))

	exitCode := 0
	if err := health.ServeHTTPAndGRPC(
		rootCtx,
		cfg.HTTPAddr,
		reg.HTTPMiddleware(httpHandler),
		cfg.GRPCAddr,
		grpcSrv,
		probe,
		cfg.ShutdownTimeout,
		log,
	); err != nil {
		log.Error("order-service exited with error", "error", err)
		exitCode = 1
	}

	rootCancel()
	bgWG.Wait()
	return exitCode
}

func envOrDefault(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

package main

import (
	"context"
	"os"
	"sync"
	"time"

	"tickr/apps/trading-platform/portfolio-service/internal/server"
	"tickr/apps/trading-platform/portfolio-service/internal/service"
	"tickr/apps/trading-platform/portfolio-service/internal/store"
	pkgauth "tickr/pkg/auth"
	"tickr/pkg/config"
	"tickr/pkg/database"
	"tickr/pkg/events"
	"tickr/pkg/health"
	"tickr/pkg/kafka"
	"tickr/pkg/logger"
	"tickr/pkg/metrics"
	"tickr/pkg/rabbitmq"
	pkgredis "tickr/pkg/redis"
	"tickr/pkg/tracing"
	ledgerv1 "tickr/shared/gen/go/ledger/v1"
	marketv1 "tickr/shared/gen/go/market/v1"
	portfoliov1 "tickr/shared/gen/go/portfolio/v1"
	"google.golang.org/grpc"
)

const serviceName = "portfolio-service"

func main() {
	os.Exit(run())
}

func run() int {
	cfg, err := config.Load(serviceName)
	if err != nil {
		return 1
	}
	if v := os.Getenv("PORTFOLIO_HTTP_ADDR"); v != "" {
		cfg.HTTPAddr = v
	} else if cfg.HTTPAddr == ":8080" {
		cfg.HTTPAddr = ":8089"
	}
	if v := os.Getenv("PORTFOLIO_GRPC_LISTEN_ADDR"); v != "" {
		cfg.GRPCAddr = v
	} else if cfg.GRPCAddr == ":9090" {
		cfg.GRPCAddr = ":9089"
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

	var cache *pkgredis.Client
	if cfg.RedisAddr != "" {
		if rc, rErr := pkgredis.NewClient(rootCtx, pkgredis.Config{Addr: cfg.RedisAddr, Password: cfg.RedisPassword}); rErr != nil {
			log.Warn("redis unavailable; portfolio summary cache disabled cleanly", "error", rErr)
		} else {
			cache = rc
			defer func() { _ = cache.Close() }()
		}
	}

	grpcClientOpts, err := pkgauth.InternalClientOptions(cfg.Environment)
	if err != nil {
		log.Error("failed to configure internal gRPC client auth", "error", err)
		return 1
	}
	ledgerConn, err := grpc.NewClient(envOrDefault("LEDGER_GRPC_ADDR", "localhost:9086"), grpcClientOpts...)
	if err != nil {
		log.Error("failed configuring ledger grpc client", "error", err)
		return 1
	}
	defer func() { _ = ledgerConn.Close() }()

	marketConn, err := grpc.NewClient(envOrDefault("MARKET_DATA_GRPC_ADDR", "localhost:9083"), grpcClientOpts...)
	if err != nil {
		log.Error("failed configuring market-data grpc client", "error", err)
		return 1
	}
	defer func() { _ = marketConn.Close() }()

	// Interface-typed on purpose: a nil *rabbitmq.Publisher stored in it would compare non-nil
	// and panic on the first settlement when RabbitMQ is unavailable.
	var rmqPub service.TaskPublisher
	rmqURL := envOrDefault("RABBITMQ_URL", "")
	if rmqURL != "" {
		p, rErr := rabbitmq.NewPublisher(rabbitmq.Config{URL: rmqURL, ConfirmTimeout: 5 * time.Second})
		if rErr != nil {
			log.Warn("rabbitmq publisher unavailable; background snapshots disabled until connected", "error", rErr)
		} else {
			rmqPub = p
			defer func() { _ = p.Close() }()
		}
	}

	st := store.NewPostgresStore(pool)
	coord := service.NewCoordinator(
		st,
		ledgerv1.NewLedgerServiceClient(ledgerConn),
		marketv1.NewMarketDataServiceClient(marketConn),
		cache,
		rmqPub,
		log,
	)

	// Recover any pending/interrupted settlements from authoritative PostgreSQL state at startup.
	if repaired, recErr := coord.RecoverPendingSettlements(rootCtx, ""); recErr != nil {
		log.Warn("startup pending settlement recovery incomplete (will retry via reconciliation)", "error", recErr)
	} else if repaired > 0 {
		log.Info("recovered pending trade settlements at startup", "count", repaired)
	}

	var bgWG sync.WaitGroup
	if len(cfg.KafkaBrokers) > 0 {
		var producer *kafka.Producer
		if p, pErr := kafka.NewProducer(kafka.ProducerConfig{Brokers: cfg.KafkaBrokers, ClientID: serviceName}); pErr != nil {
			log.Warn("kafka producer unavailable; portfolio_outbox will buffer until recovery", "error", pErr)
		} else {
			producer = p
			defer producer.Close()
			bgWG.Go(func() {
				st.RunOutboxRelay(rootCtx, producer, 100*time.Millisecond, log)
			})
		}

		if kc, cErr := kafka.NewConsumer(kafka.ConsumerConfig{
			Brokers:            cfg.KafkaBrokers,
			GroupID:            "portfolio-service-settlement-v1",
			ClientID:           serviceName + "-settlement",
			Topics:             []string{"trading.trades.executed", "trading.orders.updated", "trading.orders.cancelled"},
			Workers:            4,
			MaxRetries:         5,
			RetryBackoff:       500 * time.Millisecond,
			MaxRetryBackoff:    15 * time.Second,
			RetryUntilSuccess:  false,
			DeadLetterTopic:    "system.deadletter.events",
			DeadLetterProducer: producer,
			OnDeadLetter: func(c context.Context, topic, _ string, raw []byte, cause error) {
				coord.RecordDeadLetter(c, "KAFKA", topic, "", "", raw, cause)
			},
		}, log); cErr != nil {
			log.Warn("kafka settlement consumer unavailable", "error", cErr)
		} else {
			bgWG.Go(func() {
				_ = kc.Run(rootCtx, coord.HandleKafkaEvent)
			})
		}

		if mqConsumer, mErr := kafka.NewConsumer(kafka.ConsumerConfig{
			Brokers:  cfg.KafkaBrokers,
			GroupID:  "portfolio-service-market-v1",
			ClientID: serviceName + "-market",
			Topics:   []string{"market.quotes.updated"},
			Workers:  2,
		}, log); mErr == nil {
			bgWG.Go(func() {
				_ = mqConsumer.Run(rootCtx, coord.HandleKafkaEvent)
			})
		}
	}

	if rmqURL != "" {
		for _, queue := range []string{"portfolio.snapshots", "system.reconciliation", "reports.generate", "analytics.backfill"} {
			qName := queue
			poolRMQ, wErr := rabbitmq.NewWorkerPool(rabbitmq.Config{
				URL:           rmqURL,
				Prefetch:      8,
				RetryAttempts: 3,
				RetryBackoff:  150 * time.Millisecond,
				OnDeadLetter: func(c context.Context, q string, raw []byte, cause error) {
					coord.RecordDeadLetter(c, "RABBITMQ", q, "", "", raw, cause)
				},
			}, qName, 2, log)
			if wErr != nil {
				log.Warn("rabbitmq worker unavailable", "queue", qName, "error", wErr)
				continue
			}
			bgWG.Go(func() {
				_ = poolRMQ.Run(rootCtx, func(c context.Context, env events.Envelope) error {
					return coord.HandleRabbitTask(c, qName, env)
				})
			})
		}
	}

	probe := health.NewProbe(cfg.ServiceName)
	probe.RegisterCheck("postgres", func(c context.Context) error {
		return database.PingPostgres(c, pool)
	})

	reg := metrics.NewRegistry(cfg.ServiceName)
	httpHandler := server.NewHTTPHandler(server.HTTPConfig{
		Coordinator: coord,
		Tokens:      tokens,
		Probe:       probe,
		Metrics:     reg,
	})

	grpcSrvOpts, err := pkgauth.InternalServerOptions(cfg.Environment)
	if err != nil {
		log.Error("failed to configure internal gRPC server auth", "error", err)
		return 1
	}
	grpcSrv := grpc.NewServer(grpcSrvOpts...)
	portfoliov1.RegisterPortfolioServiceServer(grpcSrv, server.NewGRPCServer(coord))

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
		log.Error("portfolio-service exited with error", "error", err)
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

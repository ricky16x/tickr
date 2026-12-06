package main

import (
	"context"
	"net/http"
	"os"
	"sync"
	"time"

	"tickr/apps/market-simulation/market-data-api/internal/aggregator"
	"tickr/apps/market-simulation/market-data-api/internal/consumer"
	"tickr/apps/market-simulation/market-data-api/internal/server"
	"tickr/apps/market-simulation/market-data-api/internal/store"
	"tickr/apps/market-simulation/market-data-api/internal/stream"
	pkgauth "tickr/pkg/auth"
	"tickr/pkg/config"
	"tickr/pkg/database"
	"tickr/pkg/health"
	"tickr/pkg/kafka"
	"tickr/pkg/logger"
	"tickr/pkg/metrics"
	"tickr/pkg/redis"
	"tickr/pkg/tracing"
	marketv1 "tickr/shared/gen/go/market/v1"
	"google.golang.org/grpc"
)

const serviceName = "market-data-api"

func main() {
	os.Exit(run())
}

func run() int {
	cfg, err := config.Load(serviceName)
	if err != nil {
		return 1
	}
	if cfg.HTTPAddr == ":8080" {
		cfg.HTTPAddr = ":8083"
	}
	if cfg.GRPCAddr == ":9090" {
		cfg.GRPCAddr = ":9083"
	}
	if cfg.PostgresDSN == "" {
		cfg.PostgresDSN = "postgres://tickr:tickr_dev_password@localhost:5432/tickr_market_sim?sslmode=disable"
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

	var redisClient *redis.Client
	if rc, err := redis.NewClient(rootCtx, redis.Config{
		Addr:     cfg.RedisAddr,
		Password: cfg.RedisPassword,
		DB:       cfg.RedisDB,
	}); err != nil {
		log.Warn("redis unavailable; market-data-api will serve directly from postgres", "error", err)
	} else {
		redisClient = rc
		defer func() { _ = redisClient.Close() }()
	}

	quoteAgg := aggregator.NewQuoteAggregator(15 * time.Second)
	candleAgg := aggregator.NewCandleAggregator()
	bookMgr := aggregator.NewOrderBookManager()
	broadcaster := stream.NewBroadcaster(256)
	reg := metrics.NewRegistry(cfg.ServiceName)

	st := store.NewPostgresRedisStore(pool, redisClient, quoteAgg, bookMgr, store.CacheTTLs{
		Quote:      5 * time.Minute,
		OrderBook:  5 * time.Minute,
		Candles:    2 * time.Minute,
		Instrument: 10 * time.Minute,
	})

	// Seed quote reference prices from authoritative instruments table
	if instruments, err := st.ListInstruments(rootCtx, "", ""); err == nil {
		for _, inst := range instruments {
			quoteAgg.SetReferencePrice(inst.ID, inst.BasePriceMinor)
		}
	}

	var dlqProd *kafka.Producer
	if p, err := kafka.NewProducer(kafka.ProducerConfig{Brokers: cfg.KafkaBrokers, ClientID: cfg.KafkaClientID + "-dlq"}); err == nil {
		dlqProd = p
		defer dlqProd.Close()
	}

	var consumerWG sync.WaitGroup
	kConsumer, err := kafka.NewConsumer(kafka.ConsumerConfig{
		Brokers:  cfg.KafkaBrokers,
		GroupID:  cfg.KafkaGroupID,
		ClientID: cfg.KafkaClientID,
		Topics:   consumer.MarketTopics,
		Workers:  4,
	}, log)
	if err != nil {
		log.Warn("kafka consumer unavailable at startup; continuing with REST/gRPC DB queries", "error", err)
	} else {
		proc := consumer.NewProcessor(quoteAgg, candleAgg, bookMgr, redisClient, broadcaster, dlqProd, reg, log, consumer.Config{})
		consumerWG.Go(func() {
			if err := kConsumer.Run(rootCtx, proc.HandleMessage); err != nil {
				log.Error("kafka consumer exited with error", "error", err)
			}
		})
	}

	probe := health.NewProbe(cfg.ServiceName)
	probe.RegisterCheck("postgres", func(c context.Context) error {
		return database.PingPostgres(c, pool)
	})

	mux := http.NewServeMux()
	mux.Handle("GET /healthz", probe.Handler())
	mux.Handle("GET /readyz", probe.Handler())
	mux.Handle("GET /metrics", reg.Handler())

	httpHandler := server.NewHTTPHandler(st)
	httpHandler.RegisterRoutes(mux)

	grpcSrvOpts, err := pkgauth.InternalServerOptions(cfg.Environment)
	if err != nil {
		log.Error("failed to configure internal gRPC server auth", "error", err)
		return 1
	}
	grpcSrv := grpc.NewServer(grpcSrvOpts...)
	marketv1.RegisterMarketDataServiceServer(grpcSrv, server.NewGRPCServer(st, broadcaster))

	exitCode := 0
	if err := health.ServeHTTPAndGRPC(
		rootCtx,
		cfg.HTTPAddr,
		server.RequestIDMiddleware(reg.HTTPMiddleware(mux)),
		cfg.GRPCAddr,
		grpcSrv,
		probe,
		cfg.ShutdownTimeout,
		log,
	); err != nil {
		log.Error("market-data-api exited with error", "error", err)
		exitCode = 1
	}

	rootCancel()
	consumerWG.Wait()
	return exitCode
}

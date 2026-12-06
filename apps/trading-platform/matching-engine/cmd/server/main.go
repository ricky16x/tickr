package main

import (
	"context"
	"os"
	"sync"
	"time"

	"tickr/apps/trading-platform/matching-engine/internal/actors"
	"tickr/apps/trading-platform/matching-engine/internal/persistence"
	"tickr/apps/trading-platform/matching-engine/internal/recovery"
	"tickr/apps/trading-platform/matching-engine/internal/transport"
	"tickr/pkg/config"
	"tickr/pkg/database"
	"tickr/pkg/health"
	"tickr/pkg/kafka"
	"tickr/pkg/logger"
	"tickr/pkg/metrics"
	"tickr/pkg/tracing"
	matchingv1 "tickr/shared/gen/go/matching/v1"
	"google.golang.org/grpc"
	pkgauth "tickr/pkg/auth"
)

const serviceName = "matching-engine"

func main() {
	os.Exit(run())
}

func run() int {
	cfg, err := config.Load(serviceName)
	if err != nil {
		return 1
	}
	if v := os.Getenv("MATCHING_HTTP_ADDR"); v != "" {
		cfg.HTTPAddr = v
	} else if cfg.HTTPAddr == ":8080" {
		cfg.HTTPAddr = ":8088"
	}
	if v := os.Getenv("MATCHING_GRPC_LISTEN_ADDR"); v != "" {
		cfg.GRPCAddr = v
	} else if cfg.GRPCAddr == ":9090" {
		cfg.GRPCAddr = ":9088"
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

	store := persistence.NewPostgresStore(pool)
	mgr := actors.NewManager(rootCtx, actors.Config{
		QueueSize:        512,
		SnapshotInterval: 50,
		PersistTimeout:   5 * time.Second,
		Persister:        store,
	})
	defer mgr.Close()

	recovered, err := recovery.RecoverAll(rootCtx, pool)
	if err != nil {
		log.Error("failed recovering order books", "error", err)
		return 1
	}
	for _, eng := range recovered {
		if err := mgr.RestoreEngine(eng); err != nil {
			log.Error("failed registering recovered engine", "error", err)
			return 1
		}
	}
	log.Info("matching-engine recovered instruments", "count", len(recovered))

	var bgWG sync.WaitGroup
	bgWG.Go(func() {
		store.RunRetentionPruner(rootCtx, 5*time.Minute, log)
	})
	var producer *kafka.Producer
	if len(cfg.KafkaBrokers) > 0 {
		p, pErr := kafka.NewProducer(kafka.ProducerConfig{
			Brokers:  cfg.KafkaBrokers,
			ClientID: serviceName,
		})
		if pErr != nil {
			log.Warn("kafka producer unavailable; matching_outbox will buffer until recovery", "error", pErr)
		} else {
			producer = p
			defer producer.Close()
			bgWG.Go(func() {
				store.RunOutboxRelay(rootCtx, producer, 100*time.Millisecond, log)
			})
		}

		kc, cErr := kafka.NewConsumer(kafka.ConsumerConfig{
			Brokers:            cfg.KafkaBrokers,
			GroupID:            "matching-engine-v1",
			ClientID:           serviceName,
			Topics:             transport.MarketTopics,
			Workers:            4,
			MaxRetries:         3,
			RetryBackoff:       100 * time.Millisecond,
			DeadLetterTopic:    "system.deadletter.events",
			DeadLetterProducer: producer,
		}, log)
		if cErr != nil {
			log.Warn("kafka consumer unavailable at startup", "error", cErr)
		} else {
			mc := transport.NewMarketConsumer(mgr, log)
			bgWG.Go(func() {
				if err := kc.Run(rootCtx, mc.HandleMessage); err != nil {
					log.Error("market kafka consumer exited", "error", err)
				}
			})
		}
	}

	probe := health.NewProbe(cfg.ServiceName)
	probe.RegisterCheck("postgres", func(c context.Context) error {
		return database.PingPostgres(c, pool)
	})

	reg := metrics.NewRegistry(cfg.ServiceName)
	mux := probe.Handler()
	mux.Handle("GET /metrics", reg.Handler())

	grpcSrvOpts, err := pkgauth.InternalServerOptions(cfg.Environment)
	if err != nil {
		log.Error("failed to configure internal gRPC auth", "error", err)
		return 1
	}
	grpcSrv := grpc.NewServer(grpcSrvOpts...)
	matchingv1.RegisterMatchingServiceServer(grpcSrv, transport.NewGRPCServer(mgr))

	exitCode := 0
	if err := health.ServeHTTPAndGRPC(
		rootCtx,
		cfg.HTTPAddr,
		reg.HTTPMiddleware(mux),
		cfg.GRPCAddr,
		grpcSrv,
		probe,
		cfg.ShutdownTimeout,
		log,
	); err != nil {
		log.Error("matching-engine exited with error", "error", err)
		exitCode = 1
	}

	// Stop background consumers and drain actors before exporting shutdown snapshots
	// so SaveSnapshots' log_ordinal watermark aligns strictly with the exported book state.
	rootCancel()
	mgr.Close()
	bgWG.Wait()
	snaps := mgr.ExportSnapshots()
	if err := store.SaveSnapshots(context.Background(), snaps); err != nil {
		log.Warn("failed saving shutdown snapshots", "error", err)
	}
	return exitCode
}

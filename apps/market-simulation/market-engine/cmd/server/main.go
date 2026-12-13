package main

import (
	"context"
	"os"
	"strings"
	"sync"
	"time"

	"tickr/apps/market-simulation/market-engine/internal/publisher"
	"tickr/apps/market-simulation/market-engine/internal/server"
	"tickr/apps/market-simulation/market-engine/internal/sim"
	"tickr/apps/market-simulation/market-engine/internal/store"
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

const serviceName = "market-engine"

func main() {
	os.Exit(run())
}

func run() int {
	cfg, err := config.Load(serviceName)
	if err != nil {
		return 1
	}
	if cfg.HTTPAddr == ":8080" {
		cfg.HTTPAddr = ":8082"
	}
	if cfg.GRPCAddr == ":9090" {
		cfg.GRPCAddr = ":9082"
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
		log.Warn("redis unavailable at startup; continuing without cache", "error", err)
	} else {
		redisClient = rc
		defer func() { _ = redisClient.Close() }()
	}

	producer, err := kafka.NewProducer(kafka.ProducerConfig{
		Brokers:  cfg.KafkaBrokers,
		ClientID: cfg.KafkaClientID,
	})
	if err != nil {
		log.Error("failed to create kafka producer", "error", err)
		return 1
	}
	defer producer.Close()

	st := store.NewPostgresStore(pool)
	persisted, err := st.LoadState(rootCtx, 250*time.Millisecond)
	if err != nil {
		log.Error("failed loading persisted market simulation state", "error", err)
		return 1
	}

	persisted.Config.WorkerCount = 4
	persisted.Config.OutboundQueueSize = 128
	persisted.Config.BookDepth = 5
	persisted.Config.EnforceSessions = envBoolDefault("MARKET_ENFORCE_SESSIONS", true)
	engine, err := sim.NewEngine(persisted.Config, persisted.Exchanges, persisted.Instruments)
	if err != nil {
		log.Error("failed creating market simulation engine", "error", err)
		return 1
	}
	if err := st.SyncSessions(rootCtx, engine.Sessions(), engine.StatusSnapshot().LogicalTime); err != nil {
		log.Warn("failed syncing initial market sessions", "error", err)
	}

	reg := metrics.NewRegistry(cfg.ServiceName)
	pub := publisher.New(producer, redisClient, reg, log)

	var pumpWG sync.WaitGroup
	pumpWG.Go(func() {
		for {
			select {
			case <-rootCtx.Done():
				return
			case batch := <-engine.Outbound():
				if batch.Generation != engine.Generation() {
					continue
				}
				snap := engine.StatusSnapshot()
				if err := st.SaveBatchForGeneration(rootCtx, snap, batch, engine.Generation); err != nil {
					log.Error("failed persisting tick batch", "tick_sequence", batch.TickSequence, "error", err)
				}
				if batch.Generation == engine.Generation() {
					pub.PublishBatch(rootCtx, batch)
				}
			case sc := <-engine.ScenarioChanges():
				pub.PublishScenarioChange(rootCtx, sc)
			}
		}
	})

	// instrument-service writes admin changes (halts, volatility, tick size) to PostgreSQL only,
	// so poll them into the running engine instead of waiting for a restart.
	pumpWG.Go(func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-rootCtx.Done():
				return
			case <-ticker.C:
				specs, err := st.LoadInstrumentSpecs(rootCtx)
				if err != nil {
					if rootCtx.Err() == nil {
						log.Warn("failed refreshing instrument configuration", "error", err)
					}
					continue
				}
				for _, spec := range specs {
					engine.UpdateInstrument(spec)
				}
			}
		}
	})

	if persisted.Status == sim.StatusRunning {
		log.Info("recovering previously running simulation", "tick_sequence", persisted.Config.TickSequence)
		engine.Start(rootCtx)
	}

	probe := health.NewProbe(cfg.ServiceName)
	probe.RegisterCheck("postgres", func(c context.Context) error {
		return database.PingPostgres(c, pool)
	})
	probe.RegisterCheck("kafka", func(c context.Context) error {
		return producer.Ping(c)
	})

	mux := probe.Handler()
	mux.Handle("GET /metrics", reg.Handler())

	grpcSrvOpts, err := pkgauth.InternalServerOptions(cfg.Environment)
	if err != nil {
		log.Error("failed to configure internal gRPC server auth", "error", err)
		return 1
	}
	grpcSrv := grpc.NewServer(grpcSrvOpts...)
	marketv1.RegisterMarketControlServiceServer(grpcSrv, server.NewControlGRPCServer(rootCtx, engine, st))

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
		log.Error("market-engine exited with error", "error", err)
		engine.Stop()
		rootCancel()
		pumpWG.Wait()
		return 1
	}

	engine.Stop()
	rootCancel()
	pumpWG.Wait()
	return 0
}

func envBoolDefault(key string, def bool) bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv(key)))
	switch v {
	case "":
		return def
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return def
	}
}

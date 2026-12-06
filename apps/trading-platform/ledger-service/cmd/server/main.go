package main

import (
	"context"
	"os"
	"sync"
	"time"

	"tickr/apps/trading-platform/ledger-service/internal/server"
	"tickr/apps/trading-platform/ledger-service/internal/store"
	"tickr/pkg/config"
	"tickr/pkg/database"
	"tickr/pkg/health"
	"tickr/pkg/kafka"
	"tickr/pkg/logger"
	"tickr/pkg/metrics"
	"tickr/pkg/tracing"
	ledgerv1 "tickr/shared/gen/go/ledger/v1"
	pkgauth "tickr/pkg/auth"
	"google.golang.org/grpc"
)

const serviceName = "ledger-service"

func main() {
	os.Exit(run())
}

func run() int {
	cfg, err := config.Load(serviceName)
	if err != nil {
		return 1
	}
	if v := os.Getenv("LEDGER_HTTP_ADDR"); v != "" {
		cfg.HTTPAddr = v
	} else if cfg.HTTPAddr == ":8080" {
		cfg.HTTPAddr = ":8086"
	}
	if v := os.Getenv("LEDGER_GRPC_LISTEN_ADDR"); v != "" {
		cfg.GRPCAddr = v
	} else if cfg.GRPCAddr == ":9090" {
		cfg.GRPCAddr = ":9086"
	}
	if v := os.Getenv("LEDGER_POSTGRES_DSN"); v != "" {
		cfg.PostgresDSN = v
	} else {
		cfg.PostgresDSN = "postgres://tickr:tickr_dev_password@localhost:5432/tickr_ledger?sslmode=disable"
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

	probe := health.NewProbe(cfg.ServiceName)
	probe.RegisterCheck("postgres", func(c context.Context) error {
		return database.PingPostgres(c, pool)
	})

	reg := metrics.NewRegistry(cfg.ServiceName)
	mux := probe.Handler()
	mux.Handle("GET /metrics", reg.Handler())

	st := store.NewPostgresLedgerStore(pool)
	var bgWG sync.WaitGroup
	bgWG.Go(func() {
		st.RunExpirySweeper(rootCtx, 10*time.Second, log)
	})
	if len(cfg.KafkaBrokers) > 0 {
		p, pErr := kafka.NewProducer(kafka.ProducerConfig{
			Brokers:  cfg.KafkaBrokers,
			ClientID: serviceName,
		})
		if pErr != nil {
			log.Warn("kafka producer unavailable; ledger_outbox will buffer until recovery", "error", pErr)
		} else {
			defer p.Close()
			bgWG.Go(func() {
				st.RunOutboxRelay(rootCtx, p, 100*time.Millisecond, log)
			})
		}
	}

	grpcSrvOpts, err := pkgauth.InternalServerOptions(cfg.Environment)
	if err != nil {
		log.Error("failed to configure internal gRPC auth", "error", err)
		return 1
	}
	grpcSrv := grpc.NewServer(grpcSrvOpts...)
	ledgerv1.RegisterLedgerServiceServer(grpcSrv, server.NewGRPCServer(st))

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
		log.Error("ledger-service exited with error", "error", err)
		exitCode = 1
	}
	rootCancel()
	bgWG.Wait()
	return exitCode
}

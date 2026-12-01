package main

import (
	"context"
	"os"
	"sync"
	"time"

	"tickr/apps/trading-platform/notification-service/internal/server"
	"tickr/apps/trading-platform/notification-service/internal/service"
	"tickr/apps/trading-platform/notification-service/internal/store"
	pkgauth "tickr/pkg/auth"
	"tickr/pkg/config"
	"tickr/pkg/database"
	"tickr/pkg/events"
	"tickr/pkg/health"
	"tickr/pkg/kafka"
	"tickr/pkg/logger"
	"tickr/pkg/metrics"
	"tickr/pkg/rabbitmq"
	"tickr/pkg/tracing"
)

const serviceName = "notification-service"

func main() {
	os.Exit(run())
}

func run() int {
	cfg, err := config.Load(serviceName)
	if err != nil {
		return 1
	}
	if v := os.Getenv("NOTIFICATION_HTTP_ADDR"); v != "" {
		cfg.HTTPAddr = v
	} else if cfg.HTTPAddr == ":8080" {
		cfg.HTTPAddr = ":8090"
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

	var rmqPub service.TaskPublisher
	rmqURL := envOrDefault("RABBITMQ_URL", "")
	if rmqURL != "" {
		p, rErr := rabbitmq.NewPublisher(rabbitmq.Config{URL: rmqURL, ConfirmTimeout: 5 * time.Second})
		if rErr != nil {
			log.Warn("rabbitmq publisher unavailable; notifications will stay queued until connected", "error", rErr)
		} else {
			defer func() { _ = p.Close() }()
			rmqPub = p
		}
	}

	st := store.NewPostgresStore(pool)
	proc := service.NewProcessor(st, rmqPub, nil, nil, log)

	var bgWG sync.WaitGroup
	if len(cfg.KafkaBrokers) > 0 {
		var dlqProd *kafka.Producer
		if p, pErr := kafka.NewProducer(kafka.ProducerConfig{Brokers: cfg.KafkaBrokers, ClientID: serviceName}); pErr == nil {
			dlqProd = p
			defer dlqProd.Close()
		}
		if kc, cErr := kafka.NewConsumer(kafka.ConsumerConfig{
			Brokers:  cfg.KafkaBrokers,
			GroupID:  "notification-service-v1",
			ClientID: serviceName,
			Topics: []string{
				"trading.orders.accepted",
				"trading.orders.updated",
				"trading.orders.cancelled",
				"trading.risk.alerts",
				"trading.account.updated",
			},
			Workers:            4,
			MaxRetries:         3,
			RetryBackoff:       100 * time.Millisecond,
			DeadLetterTopic:    "system.deadletter.events",
			DeadLetterProducer: dlqProd,
			OnDeadLetter: func(c context.Context, topic, _ string, raw []byte, cause error) {
				proc.RecordDeadLetter(c, "KAFKA", topic, raw, cause)
			},
		}, log); cErr != nil {
			log.Warn("kafka notification consumer unavailable", "error", cErr)
		} else {
			bgWG.Go(func() {
				_ = kc.Run(rootCtx, proc.HandleKafkaEvent)
			})
		}
	}

	if rmqURL != "" {
		for _, queue := range []string{"notifications.email", "notifications.push"} {
			qName := queue
			poolRMQ, wErr := rabbitmq.NewWorkerPool(rabbitmq.Config{
				URL:           rmqURL,
				Prefetch:      16,
				RetryAttempts: 3,
				RetryBackoff:  100 * time.Millisecond,
				OnDeadLetter: func(c context.Context, q string, raw []byte, cause error) {
					proc.RecordDeadLetter(c, "RABBITMQ", q, raw, cause)
				},
			}, qName, 4, log)
			if wErr != nil {
				log.Warn("rabbitmq notification worker unavailable", "queue", qName, "error", wErr)
				continue
			}
			bgWG.Go(func() {
				_ = poolRMQ.Run(rootCtx, func(c context.Context, env events.Envelope) error {
					return proc.HandleRabbitTask(c, qName, env)
				})
			})
		}
	}

	probe := health.NewProbe(cfg.ServiceName)
	probe.RegisterCheck("postgres", func(c context.Context) error {
		return database.PingPostgres(c, pool)
	})

	reg := metrics.NewRegistry(cfg.ServiceName)
	handler := server.NewHTTPHandler(proc, tokens, probe, reg)

	exitCode := 0
	if err := health.ServeWithGracefulShutdown(
		rootCtx,
		cfg.HTTPAddr,
		reg.HTTPMiddleware(handler),
		probe,
		cfg.ShutdownTimeout,
		log,
	); err != nil {
		log.Error("notification-service exited with error", "error", err)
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

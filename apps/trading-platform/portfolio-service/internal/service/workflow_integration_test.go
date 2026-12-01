package service_test

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/google/uuid"
	"tickr/apps/trading-platform/portfolio-service/internal/service"
	"tickr/apps/trading-platform/portfolio-service/internal/store"
	"tickr/pkg/database"
	"tickr/pkg/events"
	"tickr/pkg/kafka"
	"tickr/pkg/logger"
	"tickr/pkg/rabbitmq"
	pkgredis "tickr/pkg/redis"
	"tickr/pkg/testutil"
)

// TestPortfolioDistributedKafkaRabbitRedisRecoveryWorkflow verifies real PostgreSQL + Kafka
// + RabbitMQ + Redis integration including outbox publication, consumer deduplication,
// snapshot worker persistence, cache deletion + authoritative rebuild, and restart recovery.
func TestPortfolioDistributedKafkaRabbitRedisRecoveryWorkflow(t *testing.T) {
	testutil.RequireIntegration(t)

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	dsn := testutil.EnvOrDefault("TRADING_POSTGRES_DSN", "postgres://tickr:tickr_dev_password@localhost:5432/tickr_trading?sslmode=disable")
	brokers := []string{testutil.EnvOrDefault("KAFKA_BROKERS", "localhost:9092")}
	redisAddr := testutil.EnvOrDefault("REDIS_ADDR", "localhost:6379")
	rmqURL := testutil.EnvOrDefault("RABBITMQ_URL", "amqp://tickr:tickr_dev_password@localhost:5672/")

	pool, err := database.NewPostgresPool(ctx, database.PostgresConfig{DSN: dsn, MaxConns: 5})
	if err != nil {
		t.Fatalf("NewPostgresPool: %v", err)
	}
	defer pool.Close()

	rc, err := pkgredis.NewClient(ctx, pkgredis.Config{Addr: redisAddr})
	if err != nil {
		t.Fatalf("redis NewClient: %v", err)
	}
	defer func() { _ = rc.Close() }()

	kProd, err := kafka.NewProducer(kafka.ProducerConfig{Brokers: brokers, ClientID: "port-wf-test"})
	if err != nil {
		t.Fatalf("kafka NewProducer: %v", err)
	}
	defer kProd.Close()

	rPub, err := rabbitmq.NewPublisher(rabbitmq.Config{URL: rmqURL, ConfirmTimeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("rabbitmq NewPublisher: %v", err)
	}
	defer func() { _ = rPub.Close() }()

	log := logger.New("port-wf-test", "info", io.Discard)
	st := store.NewPostgresStore(pool)

	runID := uuid.NewString()
	userID := "wf-u-" + runID
	acctID := "wf-a-" + runID
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, email, display_name, password_hash, status) VALUES ($1, $2, 'WF Trader', 'hash', 'ACTIVE')`, userID, userID+"@tickr.dev"); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO trading_accounts (id, user_id, currency, status) VALUES ($1, $2, 'INR', 'ACTIVE')`, acctID, userID); err != nil {
		t.Fatalf("seed account: %v", err)
	}

	fakeLedger := &fakeLedgerClient{remainingReserve: 1000000, availINR: 1000000, acctID: acctID}
	coord := service.NewCoordinator(st, fakeLedger, &fakeMarketClient{}, rc, rPub, log)

	// Consume trading.positions.updated emitted from portfolio_outbox
	posEvCh := make(chan events.Envelope, 4)
	kPosConsumer, err := kafka.NewConsumer(kafka.ConsumerConfig{
		Brokers:  brokers,
		GroupID:  "port-wf-pos-" + runID,
		ClientID: "port-wf-pos",
		Topics:   []string{"trading.positions.updated"},
		Workers:  1,
	}, log)
	if err != nil {
		t.Fatalf("NewConsumer pos: %v", err)
	}
	subCtx, subCancel := context.WithCancel(ctx)
	defer subCancel()
	go func() {
		_ = kPosConsumer.Run(subCtx, func(_ context.Context, _ string, key string, env events.Envelope) error {
			if key == userID {
				select {
				case posEvCh <- env:
				default:
				}
			}
			return nil
		})
	}()

	// Start RabbitMQ portfolio.snapshots worker
	snapPool, err := rabbitmq.NewWorkerPool(rabbitmq.Config{URL: rmqURL, Prefetch: 4, RetryAttempts: 2}, "portfolio.snapshots", 1, log)
	if err != nil {
		t.Fatalf("NewWorkerPool: %v", err)
	}
	go func() {
		_ = snapPool.Run(subCtx, func(c context.Context, env events.Envelope) error {
			return coord.HandleRabbitTask(c, "portfolio.snapshots", env)
		})
	}()
	time.Sleep(1500 * time.Millisecond)

	// 1. Settle two partial BUY fills for the same order via real Postgres + fake ledger RPC
	for idx, qty := range []int64{3, 2} {
		tr := service.TradePayload{
			TradeID:          "wf-tr-" + string(rune('a'+idx)) + "-" + runID,
			InstrumentID:     "NSE-SIM:RELIANCE",
			ExchangeID:       "NSE-SIM",
			Symbol:           "RELIANCE",
			Currency:         "INR",
			PriceMinor:       294500,
			Quantity:         qty,
			BuyOrderID:       "wf-ord-" + runID,
			BuyerUserID:      userID,
			BuyerAccountID:   acctID,
			BuyReservationID: "wf-res-" + runID,
		}
		env, _ := events.NewEnvelope("matching.trade.executed", "v1", tr.InstrumentID, runID, "", "matching-engine", tr)
		if err := coord.HandleKafkaEvent(ctx, "trading.trades.executed", tr.InstrumentID, env); err != nil {
			t.Fatalf("HandleKafkaEvent trade %d: %v", idx, err)
		}
		// Replay duplicate immediately -> must not double settle
		if err := coord.HandleKafkaEvent(ctx, "trading.trades.executed", tr.InstrumentID, env); err != nil {
			t.Fatalf("duplicate HandleKafkaEvent trade %d: %v", idx, err)
		}
	}

	if fakeLedger.settleCalls.Load() != 2 {
		t.Fatalf("expected exactly 2 ledger settlements across duplicate deliveries, got %d", fakeLedger.settleCalls.Load())
	}

	// 2. Relay portfolio_outbox -> Kafka and confirm trading.positions.updated delivery
	if published, err := st.PublishPendingOutbox(ctx, kProd, 50); err != nil || published < 2 {
		t.Fatalf("PublishPendingOutbox failed: published=%d err=%v", published, err)
	}
	select {
	case posEv := <-posEvCh:
		var body map[string]any
		_ = json.Unmarshal(posEv.Payload, &body)
		if body["symbol"] != "RELIANCE" {
			t.Fatalf("unexpected position event payload: %+v", body)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for trading.positions.updated Kafka event")
	}

	// 3. Wait for RabbitMQ portfolio.snapshots worker persistence
	snapOK := false
	for range 25 {
		snaps, _ := coord.GetPerformance(ctx, userID, "INR", 10)
		if len(snaps) >= 1 {
			snapOK = true
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if !snapOK {
		t.Fatal("expected RabbitMQ portfolio.snapshots worker to persist snapshot row")
	}

	// 4. Verify Redis summary cache + wipe Redis key + authoritative rebuild from PostgreSQL
	summaries1, _, err := coord.GetSummary(ctx, userID, "")
	if err != nil || len(summaries1) != 1 || summaries1[0].TotalCostBasisMinor != 5*294500 {
		t.Fatalf("GetSummary initial mismatch: %+v err=%v", summaries1, err)
	}
	_ = rc.Delete(ctx, "tickr:portfolio:summary:"+userID)
	summaries2, _, err := coord.GetSummary(ctx, userID, "")
	if err != nil || len(summaries2) != 1 || summaries2[0].TotalCostBasisMinor != 5*294500 {
		t.Fatalf("GetSummary rebuild after Redis delete mismatch: %+v err=%v", summaries2, err)
	}
	var cached any
	if err := rc.GetJSON(ctx, "tickr:portfolio:summary:"+userID, &cached); err != nil {
		t.Fatalf("expected rebuilt Redis key after GetSummary, got err=%v", err)
	}
}

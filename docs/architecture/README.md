# Platform Architecture Overview

TICKR is structured around strict separation between market simulation, core trading/ledger settlement, computational analytics, and the presentation layer:

1. **Market Simulation Platform (`apps/market-simulation/`)**:
   - **`instrument-service`** (`HTTP :8081`, `gRPC :9081`): Exchange (`NSE-SIM`, `US-SIM`) and instrument metadata, trading status, and timezone-aware session configuration.
   - **`market-engine`** (`HTTP :8082`, `gRPC :9082`): Deterministic Geometric Brownian Motion price/volume/liquidity simulation, scenario modeling, price shocks, synthetic market making, and logical simulation clock progression.
   - **`market-data-api`** (`HTTP :8083`, `gRPC :9083`): Consumes `market.*` Kafka topics (`QuoteAggregator`, `CandleAggregator`, `OrderBookManager`), updates versioned TTL-bounded Redis caches, and exposes public REST (`/api/v1/market/*`) and gRPC (`MarketDataService`) APIs with PostgreSQL fallback when Redis is unavailable.
   - **`market-admin-service`** (`HTTP :8084`): Authenticated administrative simulation control plane (`/api/v1/admin/simulation/*`) backed by audit logging and gRPC calls to `market-engine` and `instrument-service`.

2. **Paper Trading, Analytics & Client Edge (`apps/trading-platform/`, `apps/analytics-service/`, `frontend/trading-dashboard/`)**:
   - **`api-gateway`** (`HTTP/WS :8080`): Unified edge router with `/ws/v1/market`, `/ws/v1/orders`, and `/ws/v1/portfolio` WebSocket gateways (bounded queues, heartbeats, backpressure isolation, JWT channel authorization), reverse proxies for `/api/v1/market/*`, `/api/v1/auth/*`, `/api/v1/orders*`, `/api/v1/portfolio/*`, `/api/v1/notifications`, `/api/v1/analytics/*`, `/api/v1/users/me`, `/api/v1/account/balance`, and `/api/v1/matching/book/*`.
   - **`user-service`** (`HTTP :8085`, `gRPC :9085`): Argon2id authentication, HS256 access JWTs, SHA-256 refresh token rotation and revocation, RBAC (`USER`/`ADMIN`), rate limiting, `UserService` gRPC, and initial `INR`/`USD` trading account provisioning.
   - **`ledger-service`** (`HTTP :8086`, `gRPC :9086`): Authoritative ACID double-entry ledger, fund reservations (`FOR UPDATE` deterministic lock ordering), BUY settlements (`SettleTrade`) and SELL proceeds credits (`CreditTradeProceeds`), releases/expiries, idempotency, compensating reversals, `ledger_outbox`, audit trail, and reconciliation.
   - **`order-service`** (`HTTP :8087`, `gRPC :9087`): Order validation, explicit lifecycle state machine, isolated pre-trade `risk` evaluator, SHA-256 request idempotency, BUY cash reservation coordination (including post-fill excess buffer release) and SELL `positions` reservations in `tickr_trading`, transactional outbox (`order_outbox`), and matching command dispatch.
   - **`matching-engine`** (`HTTP :8088`, `gRPC :9088`): Per-instrument sequential actor model with bounded backpressure queues, price-time FIFO priority (user priority ahead of synthetic liquidity), `MARKET`/`LIMIT`/`STOP_MARKET`/`STOP_LIMIT` matching, synthetic & user-to-user execution, durable PostgreSQL command/trade logs, transactional outbox (`matching_outbox`), and snapshot + command-log crash recovery.
   - **`portfolio-service`** (`HTTP :8089`, `gRPC :9089`): Idempotent BUY/SELL trade & partial-fill settlement (`trade_settlements`), fixed-point average cost & realized/unrealized P&L (`positions`), historical valuation snapshots (`portfolio_snapshots`), transactional outbox (`portfolio_outbox`), Kafka consumers, RabbitMQ background workers, rebuildable Redis cache, and reconciliation.
   - **`notification-service`** (`HTTP :8090`): Kafka consumer dispatching idempotent `EMAIL`/`PUSH` notification jobs via RabbitMQ with retry/DLX routing and PostgreSQL audit persistence (`notifications`, `deadletter_records`).
   - **`analytics-service`** (C++20, `HTTP :8091`): Technical indicators (`SMA`, `EMA`, `RSI`, `MACD`, Bollinger Bands), statistical/risk metrics (`Sharpe`, `Sortino`, `VaR`, max drawdown, correlation, VWAP, regime classification), strategy backtesting (`MA_CROSSOVER`, `RSI_MEAN_REVERSION`) and ranking, read-only `market-data-api` candle fetcher, and native BSON/`OP_MSG` (`SCRAM-SHA-256`) persistence into MongoDB `tickr_analytics`.
   - **`trading-dashboard`** (Next.js 15 / React 19 / TypeScript, `HTTP :3000`): Interactive resizable trading workstation with live Moving Point Average charting communicating exclusively through `api-gateway` REST/WebSocket interfaces (and `market-admin-service` for operator controls).

## Shared Engineering Infrastructure (`pkg/` and `shared/`)

- `pkg/auth`: HS256 JWT issuance/verification (`TokenManager`), Bearer extraction, and RBAC helpers.
- `pkg/config`: Environment configuration loader, validation, and production-secret guardrails (`CheckSecret`).
- `pkg/logger`: Structured JSON `slog` logger with correlation, causation, and request ID propagation.
- `pkg/errors`: Canonical domain/transport `AppError` codes with HTTP and gRPC status mappings.
- `pkg/events`: Versioned event `Envelope` conforming to `shared/events/envelope.schema.json`.
- `pkg/money`: Fixed-point `int64` minor-unit monetary arithmetic (`INR`, `USD`).
- `pkg/database`: PostgreSQL (`pgxpool`) connection pool and transaction wrappers; MongoDB client wrapper.
- `pkg/redis`: Non-authoritative Redis cache (`SetJSON`/`GetJSON` with positive TTLs) and rate limiter.
- `pkg/kafka`: `franz-go` synchronous key-partitioned producer and sharded bounded-worker consumer with manual offset commits and DLQ routing.
- `pkg/rabbitmq`: `amqp091-go` publisher-confirmed producer, retry/DLX worker pool, and DLQ redrive tooling (`pkg/cmd/dlqredrive`).
- `pkg/tracing` & `pkg/metrics`: OpenTelemetry tracer setup and Prometheus instrumentation.
- `pkg/health`: `/healthz`, `/readyz`, and coordinated HTTP + gRPC graceful shutdown runner.
- `pkg/testutil`: Integration test gating and environment helpers.
- `shared/gen/go`: Generated Go and gRPC bindings from `shared/proto/` via `buf`.

## Supporting Documentation

- Diagrams and runtime data flows: [diagrams.md](diagrams.md)
- Architectural Decision Records: [docs/adr/](../adr/)
- Security review and controls: [docs/security/audit.md](../security/audit.md)

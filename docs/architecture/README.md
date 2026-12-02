# TICKR Architecture Overview

TICKR is a local-first distributed paper trading and market simulation platform built around two independent domains:

1. **Market Simulation Platform (`apps/market-simulation/`)**:
   - `market-engine` (Go): Deterministic price/volume/liquidity simulation, synthetic market maker, and logical simulation clock.
   - `instrument-service` (Go): Exchange (`NSE-SIM`, `US-SIM`) and instrument metadata, trading status, and session configuration.
   - `market-data-api` (Go): Consumes `market.*` Kafka topics (`QuoteAggregator`, `CandleAggregator`, `OrderBookManager`), updates versioned TTL-bounded Redis caches, exposes public REST (`/api/v1/market/*`) and gRPC (`MarketDataService`, including `GetHistoricalData` and `StreamQuotes`) endpoints with graceful PostgreSQL fallback when Redis is unavailable.
   - `market-admin-service` (Go): Authenticated administrative simulation controls (`/api/v1/admin/simulation/*`) backed by audit logging and gRPC calls to `market-engine` / `instrument-service`.
2. **Paper Trading Platform (`apps/trading-platform/` & `apps/analytics-service/`)**:
   - `api-gateway` (Go — Phases 3–8 implemented, HTTP `:8080`): Unified edge router with `/ws/v1/market`, `/ws/v1/orders`, and `/ws/v1/portfolio` WebSocket gateways (bounded queues, heartbeats, backpressure isolation, JWT channel auth), `/api/v1/market/*`, `/api/v1/auth/*`, `/api/v1/orders*`, `/api/v1/portfolio*`, `/api/v1/notifications`, `/api/v1/analytics/*`, `/api/v1/users/me`, `/api/v1/account/balance`, and `/api/v1/matching/book/*`.
   - `user-service` (Go — Phase 4 implemented, HTTP `:8085`, gRPC `:9085`): Argon2id authentication, HS256 access JWTs, SHA-256 refresh token rotation/revocation, RBAC (`USER`/`ADMIN`), rate limiting, `UserService` gRPC, and initial `INR`/`USD` trading account provisioning.
   - `ledger-service` (Go — Phases 4 & 7 implemented, HTTP `:8086`, gRPC `:9086`): Authoritative ACID double-entry ledger, fund reservations (`FOR UPDATE` deterministic lock ordering), BUY settlements (`SettleTrade`) and SELL proceeds credits (`CreditTradeProceeds`), releases/expiries, idempotency, compensating reversals, `ledger_outbox` (`trading.account.updated`, `system.audit.events`), audit trail, and reconciliation.
   - `order-service` (Go — Phases 5 & 7 implemented, HTTP `:8087`, gRPC `:9087`): Order validation, explicit lifecycle state machine, isolated pre-trade `risk` module, SHA-256 request idempotency, BUY cash reservation coordination (including post-fill excess buffer release) and SELL `positions` reservations in `tickr_trading`, transactional outbox (`order_outbox` emitting `trading.orders.*` and `trading.risk.alerts`), and matching command dispatch.
   - `matching-engine` (Go — Phase 6 implemented, HTTP `:8088`, gRPC `:9088`): Per-instrument sequential actor model with bounded backpressure queues, price-time FIFO priority (user priority ahead of synthetic liquidity), `MARKET`/`LIMIT`/`STOP_MARKET`/`STOP_LIMIT` matching, synthetic & user-to-user execution, durable PostgreSQL command/trade logs, transactional outbox (`matching_outbox`), and snapshot + command-log crash recovery.
   - `portfolio-service` (Go — Phase 7 implemented, HTTP `:8089`, gRPC `:9089`): Idempotent BUY/SELL trade & partial-fill settlement (`trade_settlements`), exact fixed-point average cost & realized/unrealized P&L (`positions`), historical valuation snapshots (`portfolio_snapshots`), transactional outbox (`portfolio_outbox`), Kafka execution/quote consumers, RabbitMQ workers (`portfolio.snapshots`, `system.reconciliation`, `reports.generate`, `analytics.backfill`), rebuildable Redis cache, and startup/on-demand reconciliation.
   - `notification-service` (Go — Phase 7 implemented, HTTP `:8090`): Kafka consumer dispatching idempotent `EMAIL`/`PUSH` notification jobs via RabbitMQ (`notifications.email`, `notifications.push`) with retries, DLX routing, and PostgreSQL audit persistence (`notifications`, `deadletter_records`).
   - `analytics-service` (C++20 — Phase 8 implemented, HTTP `:8091`): Technical indicators (`SMA`, `EMA`, `RSI`, `MACD`, Bollinger), risk/statistical metrics (`Sharpe`, `Sortino`, `VaR`, max drawdown, correlation, volume/VWAP, regime classification), strategy backtesting (`MA_CROSSOVER`, `RSI_MEAN_REVERSION`) and ranking, read-only `market-data-api` candle fetcher, and native BSON/`OP_MSG` (`SCRAM-SHA-256`) persistence into MongoDB `tickr_analytics`.

> Diagrams (containers, order lifecycle, failure/recovery, deployment topologies): [diagrams.md](diagrams.md). Frontend: [../frontend/README.md](../frontend/README.md). Security review: [../security/audit.md](../security/audit.md).

## Shared Engineering Infrastructure (`pkg/` and `shared/`)

- `pkg/auth`: HS256 JWT issuance/verification (`TokenManager`), Bearer extraction, and RBAC role helpers.

- `pkg/config`: Typed environment configuration loader and validation.
- `pkg/logger`: Structured JSON `slog` logger with correlation, causation, and request ID context helpers.
- `pkg/errors`: Canonical domain/transport `AppError` codes with HTTP and gRPC status mappings.
- `pkg/events`: Versioned event `Envelope` conforming to `shared/events/envelope.schema.json`.
- `pkg/money`: Fixed-point `int64` minor-unit monetary arithmetic (`INR`, `USD`).
- `pkg/database`: PostgreSQL (`pgxpool`) connection pool and transaction wrappers; MongoDB client wrapper.
- `pkg/redis`: Non-authoritative Redis cache (`SetJSON`/`GetJSON` with explicit TTLs) and rate limiter.
- `pkg/kafka`: `franz-go` synchronous key-partitioned producer and sharded bounded-worker consumer with manual offset commits.
- `pkg/rabbitmq`: `amqp091-go` publisher-confirmed producer and manual-ack worker pool with DLX routing.
- `pkg/tracing` & `pkg/metrics`: OpenTelemetry tracer setup and Prometheus registry/HTTP middleware.
- `pkg/health`: `/healthz`, `/readyz`, and coordinated HTTP + gRPC graceful shutdown runner.
- `pkg/testutil`: Shared integration test gating and environment helpers.
- `shared/gen/go`: Generated Go and gRPC bindings from `shared/proto/` via `buf`.

## Structural Deviations & Notes

- **Frontend Location**: `frontend/trading-dashboard/` is placed at the repository root (without a duplicate `apps/frontend/` directory) to maintain a single unambiguous workspace root for Next.js.
- **Additional Shared Packages**: `pkg/health`, `pkg/errors`, `pkg/events`, and `pkg/testutil` were added alongside the initial `pkg/` directories to centralize standard readiness/shutdown, error mapping, versioned event envelopes, and integration test helpers without code duplication.

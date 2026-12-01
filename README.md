# TICKR

**Every Tick. Every Trade. Every System.**

TICKR is a local-first distributed market simulation and paper trading platform built with **Go**, **C++20**, and **Next.js (JavaScript)**, backed by **PostgreSQL**, **MongoDB**, **Redis**, **Apache Kafka**, and **RabbitMQ**.

> **Disclaimer:** TICKR operates exclusively on internally generated synthetic market data and virtual funds. It does not connect to real stock exchanges, brokerages, or external market feeds.

## Repository Layout

- `apps/market-simulation/`: Market Simulation Platform (Go — Phase 2 implemented):
  - `instrument-service` (HTTP `:8081`, gRPC `:9081`): Exchange & instrument metadata and timezone-aware sessions (`NSE-SIM` / `US-SIM`)
  - `market-engine` (HTTP `:8082`, gRPC `:9082`): Deterministic GBM price engine, scenarios, shocks, synthetic market maker, Kafka & Redis publisher
  - `market-data-api` (HTTP `:8083`, gRPC `:9083`): Kafka `market.*` consumer, quote/candle/order-book aggregators, Redis cache, `/api/v1/market/*` REST & `MarketDataService` gRPC endpoints (including `GetHistoricalData` and `StreamQuotes`)
  - `market-admin-service` (HTTP `:8084`): Protected `/api/v1/admin/simulation/*` control endpoints
- `apps/trading-platform/`: Paper Trading Platform workspaces (Go):
  - `api-gateway` (HTTP `:8080`, implemented Phases 3–8): Edge HTTP proxies, `/ws/v1/market`, `/ws/v1/orders`, and `/ws/v1/portfolio` WebSocket gateways, JWT verification, `/api/v1/users/me`, `/api/v1/account/balance`, `/api/v1/orders*`, `/api/v1/portfolio/*`, `/api/v1/notifications`, `/api/v1/analytics/*`, and `/api/v1/matching/book/*`
  - `user-service` (HTTP `:8085`, gRPC `:9085`, implemented Phase 4): Argon2id auth, HS256 JWTs, refresh rotation, RBAC (`USER`/`ADMIN`), simulated trading account provisioning
  - `ledger-service` (HTTP `:8086`, gRPC `:9086`, implemented Phases 4 & 7): ACID double-entry ledger, fund reservations, BUY settlements & SELL proceeds credits, reversals, `ledger_outbox`, reconciliation
  - `order-service` (HTTP `:8087`, gRPC `:9087`, implemented Phases 5 & 7): Order validation, lifecycle state machine, isolated pre-trade risk engine, cash/share reservation coordination, idempotency, transactional outbox (`order_outbox` + risk alerts)
  - `matching-engine` (HTTP `:8088`, gRPC `:9088`, implemented Phase 6): Per-instrument actor engine, price-time FIFO priority, synthetic & user-to-user matching, durable trade logs, snapshots & deterministic crash replay
  - `portfolio-service` (HTTP `:8089`, gRPC `:9089`, implemented Phase 7): Idempotent trade & partial-fill settlement, exact cost basis & P&L, RabbitMQ snapshot/reconciliation workers, rebuildable Redis cache
  - `notification-service` (HTTP `:8090`, implemented Phase 7): Kafka -> RabbitMQ email/push dispatch with retries, DLX, and PostgreSQL audit persistence
- `apps/analytics-service/` (HTTP `:8091`, implemented Phase 8): C++20 computational analytics & backtesting engine (`SMA`, `EMA`, `RSI`, `MACD`, Bollinger Bands, `Sharpe`/`Sortino`/`VaR`/drawdown/correlation/regime, `MA_CROSSOVER` & `RSI_MEAN_REVERSION` backtests, strategy comparisons, native MongoDB `OP_MSG` + `SCRAM-SHA-256` persistence)
- `frontend/trading-dashboard/`: Web terminal & dashboard (Next.js / React / JavaScript / Tailwind CSS)
- `pkg/`: Shared Go infrastructure packages (`config`, `logger`, `errors`, `events`, `money`, `database`, `redis`, `kafka`, `rabbitmq`, `tracing`, `metrics`, `health`, `testutil`)
- `shared/`: Shared Protocol Buffer contracts (`proto/`), generated Go/gRPC bindings (`gen/go/`), event envelope schemas (`events/`), and schemas (`schemas/`)
- `infrastructure/`: Database init scripts, SQL migrations, and broker configurations
- `scripts/`: Development and verification scripts
- `docs/`: Architecture, API, database, events, runbooks, and ADRs (`docs/adr/`)

## Quick Start

1. Configure environment variables:

```bash
cp .env.example .env
```

2. Start PostgreSQL, MongoDB, Redis, Kafka, and RabbitMQ:

```bash
make dev
```

3. Verify infrastructure, run PostgreSQL migrations (schema + seed data), and generate Protobufs if needed:

```bash
make verify-infra
make migrate
make proto
```

4. Build, test, and lint all workspaces:

```bash
make web-install
make build
make test
make lint
```

5. Run live integration tests and the 4-service Market Simulation E2E check:

```bash
make go-test-integration
./scripts/verify-market-sim.sh
./scripts/verify-phase3-phase4.sh
./scripts/verify-phase5-phase6.sh
./scripts/verify-phase7.sh
```

6. Stop infrastructure containers (preserving persistent volumes):

```bash
make down
```

See [docs/runbooks/README.md](docs/runbooks/README.md) for troubleshooting and volume reset commands.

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
- `frontend/trading-dashboard/` (`:3000`, Phase 9): Institutional-style trading workstation — Overview, Markets, Trading Terminal, Portfolio, Orders, Watchlists, Strategy Lab, Admin, Observatory (Next.js / React / JavaScript / Tailwind CSS, canvas charts). See [docs/frontend/README.md](docs/frontend/README.md)
- `pkg/`: Shared Go infrastructure packages (`config`, `logger`, `errors`, `events`, `money`, `database`, `redis`, `kafka`, `rabbitmq`, `tracing`, `metrics`, `health`, `testutil`)
- `shared/`: Shared Protocol Buffer contracts (`proto/`), generated Go/gRPC bindings (`gen/go/`), event envelope schemas (`events/`), and schemas (`schemas/`)
- `infrastructure/`: Database init scripts, SQL migrations, and broker configurations
- `deployments/`: Dockerfiles, Kubernetes (kind) manifests; `docker-compose.app.yml`: full application stack (Phase 10)
- `scripts/`: Development and verification scripts (`verify-phase10.sh` = benchmarks, integration, live, chaos)
- `tests/load/`: load + integrity test against the gateway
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

## Run the whole system (Docker Compose)

Prerequisites: Docker with Compose v2 (about 8 GB RAM free). Node 22 / Go 1.26 / CMake are only needed to build or test outside containers.

```bash
cp .env.example .env     # JWT_SECRET, ADMIN_API_KEY and ADMIN_JWT_SECRET are required
make app-up              # infra + migrations + 12 backend services + web + Prometheus/Grafana/Jaeger
make app-ps              # wait until everything is healthy
```

1. Open http://localhost:3000 and **register** — the backend funds the account with simulated INR and USD.
2. Open **Admin**, enter `ADMIN_API_KEY` from `.env`, press **Start** to run the market simulation, then trade from **Trading**.
3. Dashboards: Grafana http://localhost:3001 (`admin` / `tickr_dev_password`), Prometheus :9090, Jaeger :16686.

| Task | Command |
|------|---------|
| Stop (keep data) / wipe everything | `make app-down` / `docker compose -f docker-compose.yml -f docker-compose.app.yml down -v` |
| Local Kubernetes | `make k8s-up` / `make k8s-down` (needs kind + kubectl) |
| Frontend dev server | `npm install && npm run dev:web` (backend must be running on :8080/:8084) |
| Frontend tests / lint / build | `npm run test:web` · `npm run lint:web` · `npm run build:web` |
| Phase 10 static verification (no Docker) | `make verify-phase10` |
| Matching throughput benchmark | `make bench-matching` |
| Infra integration, live stack, chaos | `./scripts/verify-phase10.sh integration \| live \| chaos` |
| Load + integrity test | `make load-test` (or `node tests/load/loadtest.mjs --users 50 --orders 100`) |
| Redrive dead-lettered messages | `RABBITMQ_URL=… make dlq-redrive` |

## Documentation

[Architecture](docs/architecture/README.md) · [diagrams](docs/architecture/diagrams.md) · [API](docs/api/README.md) · [realtime & errors](docs/api/realtime-and-errors.md) ·
[database](docs/database/README.md) · [ERD](docs/database/erd.md) · [events](docs/events/README.md) · [event flows](docs/events/flows.md) ·
[frontend](docs/frontend/README.md) · [deployments](deployments/README.md) · [runbooks](docs/runbooks/README.md) · [operations & incidents](docs/runbooks/operations.md) ·
[security review](docs/security/audit.md) · [ADRs](docs/adr/).

See [docs/runbooks/README.md](docs/runbooks/README.md) for troubleshooting and volume reset commands.

# TICKR — Distributed Market Simulation & Paper Trading Platform

**Every Tick. Every Trade. Every System.**

TICKR is a polyglot, local-first distributed market simulation and paper trading platform built with **Go**, **C++20**, and **Next.js (TypeScript)**, backed by **PostgreSQL**, **MongoDB**, **Redis**, **Apache Kafka**, and **RabbitMQ**, with integrated **Prometheus**, **Grafana**, and **OpenTelemetry / Jaeger** observability.

> **Simulation Disclaimer:** TICKR operates exclusively on internally generated synthetic market data and virtual balances (`INR` and `USD`). It does not connect to external stock exchanges, brokerages, or live financial feeds.

---

## System Architecture

### 1. Market Simulation Services (`apps/market-simulation/`)
- **`instrument-service`** (`HTTP :8081`, `gRPC :9081`): Authoritative exchange (`NSE-SIM`, `US-SIM`) and instrument metadata, tick/lot specifications, and timezone-aware trading session schedules.
- **`market-engine`** (`HTTP :8082`, `gRPC :9082`): Deterministic Geometric Brownian Motion (GBM) price simulator supporting scenario profiles, administrative price shocks, synthetic market-maker order books, logical simulation clock progression, and Kafka/Redis publication.
- **`market-data-api`** (`HTTP :8083`, `gRPC :9083`): Kafka `market.*` consumer maintaining versioned TTL-bounded Redis caches and PostgreSQL time-series persistence, exposing public REST (`/api/v1/market/*`) and gRPC (`MarketDataService`) interfaces.
- **`market-admin-service`** (`HTTP :8084`): Protected administrative simulation control plane (`/api/v1/admin/simulation/*`) authenticated via `X-Admin-API-Key` or admin JWT.

### 2. Core Trading & Settlement Services (`apps/trading-platform/`)
- **`api-gateway`** (`HTTP/WS :8080`): Unified client entry point providing HTTP reverse proxying, HS256 JWT enforcement with downstream `X-Verified-User-ID` injection, balance aggregation (`/api/v1/account/balance`), order-book inspection (`/api/v1/matching/book/*`), and user-isolated WebSocket feeds (`/ws/v1/market`, `/ws/v1/orders`, `/ws/v1/portfolio`).
- **`user-service`** (`HTTP :8085`, `gRPC :9085`): Argon2id credential verification, HS256 access tokens, atomic SHA-256 refresh token rotation, role-based access control (`USER`/`ADMIN`), and initial simulated account provisioning.
- **`ledger-service`** (`HTTP :8086`, `gRPC :9086`): ACID double-entry financial ledger (`ledger_accounts`, immutable `ledger_entries`, deterministic `FOR UPDATE` row locking), fund reservations, BUY/SELL trade settlements, reversals, transactional outbox (`ledger_outbox`), and balance reconciliation.
- **`order-service`** (`HTTP :8087`, `gRPC :9087`): Order validation, lifecycle state transitions, isolated pre-trade risk evaluation, SHA-256 request idempotency, cash/share reservation orchestration, transactional outbox (`order_outbox`), and matching command dispatch.
- **`matching-engine`** (`HTTP :8088`, `gRPC :9088`): Per-instrument sequential actor engine with bounded backpressure queues, price-time FIFO matching priority (user orders prioritized ahead of synthetic liquidity), `MARKET`/`LIMIT`/`STOP_MARKET`/`STOP_LIMIT` execution, durable trade/command logs, transactional outbox (`matching_outbox`), and snapshot replay recovery.
- **`portfolio-service`** (`HTTP :8089`, `gRPC :9089`): Idempotent trade and partial-fill settlement (`trade_settlements`), fixed-point average cost basis and realized/unrealized P&L (`positions`), valuation snapshots (`portfolio_snapshots`), RabbitMQ workers, Redis projection cache, and full ledger/trade reconciliation.
- **`notification-service`** (`HTTP :8090`): Event-driven Kafka consumer and RabbitMQ worker dispatcher for `EMAIL`/`PUSH` delivery with retry queues, dead-letter tracking (`deadletter_records`), and PostgreSQL audit persistence.

### 3. Computational Analytics Engine (`apps/analytics-service/`)
- **`analytics-service`** (`HTTP :8091`): Native C++20 engine implementing technical indicators (`SMA`, `EMA`, `RSI`, `MACD`, Bollinger Bands), risk metrics (`Sharpe`, `Sortino`, `VaR`, max drawdown, correlation, VWAP, regime classification), strategy backtesting (`MA_CROSSOVER`, `RSI_MEAN_REVERSION`), Sharpe-ranked strategy comparisons, and OpenSSL `SCRAM-SHA-256` / `OP_MSG` BSON persistence into MongoDB (`tickr_analytics`).

### 4. Web Trading Workstation (`frontend/trading-dashboard/`)
- **Trading Dashboard** (`HTTP :3000`): Next.js 15 (App Router, strict TypeScript) institutional trading workstation built with Tailwind CSS and hardware-accelerated `lightweight-charts` canvas rendering across `/overview`, `/markets`, `/trading` (with draggable pane resizing, live `MA` overlay, and `Trading Info` guide), `/portfolio`, `/orders`, `/watchlists`, `/strategy-lab`, `/admin`, and `/observatory`. Refer to [docs/frontend/README.md](docs/frontend/README.md).

### 5. Shared Libraries & Deployment Tooling
- `pkg/`: Shared Go infrastructure packages (`auth`, `config`, `logger`, `errors`, `events`, `money`, `database`, `redis`, `kafka`, `rabbitmq`, `tracing`, `metrics`, `health`, `testutil`, `cmd/dlqredrive`).
- `shared/`: Protocol Buffer contracts (`proto/`), generated Go/gRPC stubs (`gen/go/`), and canonical JSON schemas (`events/`, `schemas/`).
- `infrastructure/`: PostgreSQL migrations, MongoDB collection validators, broker initialization, and Prometheus/Grafana/PostgreSQL Exporter configurations.
- `deployments/`: Multi-stage container definitions (`docker/`), Kubernetes manifests (`k8s/`), and full-stack Compose orchestration (`docker-compose.app.yml`).
- `scripts/` & `tests/`: Infrastructure verification harnesses, database seeding/migration scripts, deployment consistency validators, and black-box load/integrity suites.

---

## Execution Workflows

### Option A — Containerized Full Stack (Docker Compose)

Prerequisites: Docker Engine with Compose v2 (~8 GB available RAM).

```bash
cp .env.example .env
make app-up
make app-ps
```

- **Trading Workstation UI**: http://localhost:3000 (register an account for initial virtual `INR` and `USD` funding; start market simulation in `/admin` using `ADMIN_API_KEY` from `.env`).
- **API Gateway**: http://localhost:8080 (`REST` and `WebSocket`).
- **Observability**: Grafana at http://localhost:3001 (`admin` / `tickr_dev_password`), Prometheus at http://localhost:9090, Jaeger UI at http://localhost:16686.

### Option B — Local Toolchain Development

Prerequisites: Go `1.26+`, Node.js `22+`, GCC/Clang (`C++20`), `cmake`, `cppcheck`, `libssl-dev`, `libjsoncpp-dev`, `libgtest-dev`, Python `3` (`PyYAML`), and Docker Compose for infrastructure.

```bash
cp .env.example .env
make dev
make verify-infra
make migrate
make web-install
make build
make test
make lint
make web-test
```

To verify containerized/host integration and operational integrity:

```bash
make verify-static
make validate-deployments
make go-test-integration
make verify-integration
make bench-matching
make load-test
```

### Cluster & Stack Lifecycle

| Operation | Command |
|---|---|
| Stop containerized stack (preserve volumes) | `make app-down` |
| Stop all containers and remove volumes | `docker compose -f docker-compose.yml -f docker-compose.app.yml down -v` |
| Deploy to local `kind` Kubernetes cluster | `make k8s-up` / `make k8s-down` |
| Verify live stack observability, logs, traces, and load integrity | `make verify-live` |
| Execute service kill-and-recovery chaos verification | `make verify-chaos` |
| Redrive dead-lettered RabbitMQ tasks | `RABBITMQ_URL=amqp://... make dlq-redrive` |

---

## Documentation Index

- **Architecture & Decisions**: [Architecture Overview](docs/architecture/README.md) · [System Diagrams](docs/architecture/diagrams.md) · [Architecture Decision Records](docs/adr/)
- **Interfaces & Contracts**: [API Reference](docs/api/README.md) · [Realtime & Error Contracts](docs/api/realtime-and-errors.md) · [Event Architecture](docs/events/README.md) · [Event Flows](docs/events/flows.md)
- **Persistence**: [Database Architecture](docs/database/README.md) · [Entity-Relationship Diagram](docs/database/erd.md)
- **Frontend & Analytics**: [Frontend Workstation](docs/frontend/README.md) · [C++20 Analytics Service](apps/analytics-service/README.md)
- **Operations, Deployment & Security**: [Deployments](deployments/README.md) · [Infrastructure Runbook](docs/runbooks/README.md) · [Operations & Incident Playbooks](docs/runbooks/operations.md) · [Security Review](docs/security/audit.md)

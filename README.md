# TICKR

**Every Tick. Every Trade. Every System.**

TICKR is a local-first distributed market simulation and paper trading platform built with **Go**, **C++20**, and **Next.js (JavaScript)**, backed by **PostgreSQL**, **MongoDB**, **Redis**, **Apache Kafka**, and **RabbitMQ**.

> **Disclaimer:** TICKR operates exclusively on internally generated synthetic market data and virtual funds. It does not connect to real stock exchanges, brokerages, or external market feeds.

## Repository Layout

- `apps/market-simulation/`: Market Engine, Instrument Service, Market Data API, Market Admin Service (Go)
- `apps/trading-platform/`: API Gateway, User, Order, Matching Engine, Portfolio, Ledger, Notification Services (Go)
- `apps/analytics-service/`: Computational analytics & backtesting engine (C++20 / CMake / GoogleTest)
- `frontend/trading-dashboard/`: Web terminal & dashboard (Next.js / React / JavaScript / Tailwind CSS)
- `pkg/`: Shared Go libraries (`config`, `logger`, `money`, `health`, and Phase 1B scaffolds)
- `shared/`: Shared Protocol Buffer contracts (`proto/`), event envelope schemas (`events/`), and schemas (`schemas/`)
- `infrastructure/`: Database init scripts, SQL migrations, and broker configurations
- `scripts/`: Development and verification scripts
- `docs/`: Architecture, API, database, events, runbooks, and ADRs (`docs/adr/`)

## Quick Start (Phase 1A Infrastructure)

1. Configure environment variables:

```bash
cp .env.example .env
```

2. Start PostgreSQL, MongoDB, Redis, Kafka, and RabbitMQ:

```bash
make dev
```

3. Verify all containers, databases, topics, and queues:

```bash
make verify-infra
make migrate
```

4. Build and test workspaces:

```bash
make web-install
make build
make test
make lint
```

5. Stop infrastructure containers (preserving persistent volumes):

```bash
make down
```

See [docs/runbooks/README.md](file:///home/ricky16x/Desktop/tickr/docs/runbooks/README.md) for troubleshooting and volume reset commands.

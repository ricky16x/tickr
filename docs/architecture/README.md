# TICKR Architecture Overview

TICKR is a local-first distributed paper trading and market simulation platform built around two independent domains:

1. **Market Simulation Platform (`apps/market-simulation/`)**:
   - `market-engine` (Go): Deterministic price/volume/liquidity simulation and market clock.
   - `instrument-service` (Go): Exchange (`NSE-SIM`, `US-SIM`) and instrument metadata.
   - `market-data-api` (Go): Quotes, candles, order-book snapshots, and Kafka publication.
   - `market-admin-service` (Go): Authenticated administrative simulation controls.
2. **Paper Trading Platform (`apps/trading-platform/` & `apps/analytics-service/`)**:
   - `api-gateway` (Go): Public REST (`/api/v1`) and WebSocket (`/ws/v1/*`) entry point.
   - `user-service` (Go): Authentication, authorization, user profiles, and roles.
   - `order-service` (Go): Order validation, pre-trade risk checks, idempotency, and outbox persistence.
   - `matching-engine` (Go): Per-instrument actor-inspired price-time priority matching.
   - `portfolio-service` (Go): Holdings, valuations, and realized/unrealized P&L.
   - `ledger-service` (Go): Authoritative double-entry accounting, fund reservations, and settlements.
   - `notification-service` (Go): Asynchronous email/push notifications and report jobs via RabbitMQ.
   - `analytics-service` (C++20): Technical indicators, risk metrics, and historical backtesting via gRPC.

## Structural Deviations & Phase 1A Notes

- **Frontend Location**: `frontend/trading-dashboard/` is placed at the repository root (without a duplicate `apps/frontend/` directory) to maintain a single unambiguous workspace root for Next.js.
- **Shared `pkg/health`**: Added alongside `pkg/{config,logger,money,...}` so all 11 Go services share standard `/healthz`, `/readyz`, and `SIGINT`/`SIGTERM` graceful shutdown without duplicated boilerplate.
- **Phase 1B Scaffolds**: `pkg/{database,kafka,rabbitmq,redis,tracing,metrics}` currently contain `doc.go` package stubs and will be implemented in Phase 1B.

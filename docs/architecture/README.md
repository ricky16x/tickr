# TICKR Architecture Overview

TICKR is a local-first distributed paper trading and market simulation platform built around two independent domains:

1. **Market Simulation Platform (`apps/market-simulation/`)**:
   - `market-engine` (Go): Deterministic price/volume/liquidity simulation, synthetic market maker, and logical simulation clock.
   - `instrument-service` (Go): Exchange (`NSE-SIM`, `US-SIM`) and instrument metadata, trading status, and session configuration.
   - `market-data-api` (Go): Consumes `market.*` Kafka topics (`QuoteAggregator`, `CandleAggregator`, `OrderBookManager`), updates versioned TTL-bounded Redis caches, exposes public REST (`/api/v1/market/*`) and gRPC (`MarketDataService`, including `GetHistoricalData` and `StreamQuotes`) endpoints with graceful PostgreSQL fallback when Redis is unavailable.
   - `market-admin-service` (Go): Authenticated administrative simulation controls (`/api/v1/admin/simulation/*`) backed by audit logging and gRPC calls to `market-engine` / `instrument-service`.
2. **Paper Trading Platform (`apps/trading-platform/` & `apps/analytics-service/`)**:
   - `api-gateway` (Go — Phases 3–4 implemented, HTTP `:8080`): Unified edge router with `/ws/v1/market` WebSocket gateway (bounded queues, heartbeats, backpressure isolation, protected `account` channel authentication), JWT middleware, `/api/v1/market/*` & `/api/v1/auth/*` reverse proxies, `/api/v1/users/me`, and `/api/v1/account/balance`.
   - `user-service` (Go — Phase 4 implemented, HTTP `:8085`, gRPC `:9085`): Argon2id authentication, HS256 access JWTs, SHA-256 refresh token rotation/revocation, RBAC (`USER`/`ADMIN`), rate limiting, `UserService` gRPC, and initial `INR`/`USD` trading account provisioning.
   - `ledger-service` (Go — Phase 4 implemented, HTTP `:8086`, gRPC `:9086`): Authoritative ACID double-entry ledger, fund reservations (`FOR UPDATE` deterministic lock ordering), partial settlements, releases/expiries, idempotency, compensating reversals, audit trail, and reconciliation.
   - Remaining services (`order-service`, `matching-engine`, `portfolio-service`, `notification-service`) and `apps/analytics-service/` (C++20) are initialized as workspaces and will be implemented in Phases 5–8.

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

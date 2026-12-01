# ADR 0009: C++20 Analytics Engine & MongoDB Document Persistence

- **Status**: Accepted
- **Date**: 2026-12-02

## Context

Phase 8 requires a high-throughput C++20 computational engine for technical indicators, risk evaluation, strategy backtesting, and strategy comparison, integrated with the Go platform and persisting analytical outputs to MongoDB (`tickr_analytics`) without touching authoritative PostgreSQL financial ledgers or order state.

Additionally, the host environment does not provide `libmongocxx`/`bsoncxx` or C++ gRPC (`protoc`/`grpc_cpp_plugin`/`libgrpc++`/`libprotobuf`), while providing standard C++20 (`g++`), `OpenSSL::Crypto`, `jsoncpp`, `GoogleTest`, and `cppcheck`.

## Decision

1. **Zero-External-Driver Native MongoDB Client**:
   Implement a strict BSON codec (`bson.hpp/.cpp`) and `OP_MSG` TCP client (`mongo_client.hpp/.cpp`) using `OpenSSL::Crypto` (`SCRAM-SHA-256`) conforming to the `$jsonSchema` validation rules in [01-init-collections.js](../../infrastructure/mongodb/init/01-init-collections.js) (`bsonType: "int"` for `schema_version`, UTC date types for `created_at`/`updated_at`).
2. **Compact Backtest Persistence**:
   Cap stored `equity_curve` samples per `backtest_runs` document (~500 downsampled points) to keep MongoDB documents compact well below the 16 MiB BSON limit.
3. **Gateway-Terminated HTTP/JSON Boundary**:
   Expose `analytics-service` over bounded-worker HTTP/1.1 (`:8091`) with `/healthz`, `/readyz`, `/metrics`, and `/api/v1/analytics/*`, routed through `api-gateway` (`verifiedProxyHandler`) enforcing JWT auth and injecting `X-Verified-User-ID` for strict `owner_id` isolation across strategies, backtests, comparisons, reports, and scenarios. Market candles are fetched read-only from `market-data-api` (`HttpMarketDataClient`).
4. **Pure Core Modules Under Sanitizers & `cppcheck`**:
   Keep all math/backtest/BSON logic strictly decoupled from transport behind interfaces (`AnalyticsRepository`, `MarketDataSource`) so 100% of computational and routing logic executes fast under `-fsanitize=address,undefined` and passes `cppcheck`.

## Consequences

- `analytics-service` builds cleanly with system packages and verifies directly against live MongoDB `$jsonSchema` validators via `TICKR_INTEGRATION_TESTS=1`.
- Authoritative PostgreSQL state remains strictly untouched by C++ analytics workloads.
- C++ gRPC bindings for [analytics.proto](../../shared/proto/analytics/v1/analytics.proto) can be added cleanly on hosts with `libgrpc++` installed by adding a gRPC transport adapter alongside `HttpServer` calling the same `AnalyticsCoordinator`.

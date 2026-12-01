# ADR-0002: Strict Database Ownership Boundaries

- **Status:** Accepted
- **Date:** 2026-12-01

## Context

TICKR uses PostgreSQL, MongoDB, and Redis. Without strict ownership rules, financial balances or orders could accidentally drift across multiple stores.

## Decision

1. **PostgreSQL** is the sole authoritative transactional database for all ACID-critical state (users, accounts, orders, trades, positions, double-entry ledger, reservations, settlements, outbox, and market simulation metadata/candles), isolated into domain databases (`tickr_market_sim`, `tickr_trading`, `tickr_ledger`).
2. **MongoDB** (`tickr_analytics`) stores flexible document-oriented outputs only (`backtest_runs`, `strategy_definitions`, `simulation_scenarios`, `analytics_reports`, `strategy_comparisons`) with strict JSON Schema validation.
3. **Redis** serves strictly as a non-authoritative cache, rate limiter, and WebSocket coordination layer.

## Consequences

- Cross-service workflows cannot share ACID database transactions and must use explicit Saga patterns, idempotency keys, and transactional outboxes.
- Redis or MongoDB outages must never corrupt financial balances or halt order settlement.

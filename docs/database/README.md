# Database Architecture & Ownership

TICKR enforces strict ownership separation across three database engines:

## 1. PostgreSQL (Authoritative Transactional Database)

PostgreSQL is the sole authoritative database for all ACID-critical state. Three logical databases isolate domain ownership inside the local PostgreSQL instance:

- `tickr_market_sim`: Markets, instruments, sessions, simulation configs, historical candles/events.
- `tickr_trading`: Users, accounts, orders, order events, trades, positions, watchlists, idempotency keys, outbox events.
- `tickr_ledger`: Ledger accounts, ledger transactions, immutable double-entry ledger entries, fund reservations, settlements, audit & reconciliation records.

Migrations live under `infrastructure/postgres/migrations/<domain>/`.

## 2. MongoDB (Flexible Document Store)

Database: `tickr_analytics`. Schema-validated collections initialized by [01-init-collections.js](file:///home/ricky16x/Desktop/tickr/infrastructure/mongodb/init/01-init-collections.js):

- `backtest_runs`
- `strategy_definitions`
- `simulation_scenarios`
- `analytics_reports`
- `strategy_comparisons`

MongoDB must never own authoritative financial balances, orders, trades, or portfolio positions.

## 3. Redis (Cache & Coordination)

Configured via [redis.conf](file:///home/ricky16x/Desktop/tickr/infrastructure/redis/redis.conf) for latest quotes, order-book snapshots, rate limiting, WebSocket fan-out, and ephemeral session state. Redis is never authoritative.

# Database Architecture & Ownership

> Entity-relationship diagrams: [erd.md](erd.md).

TICKR enforces strict ownership separation across three database engines:

## 1. PostgreSQL (Authoritative Transactional Database)

PostgreSQL is the sole authoritative database for all ACID-critical state. Three logical databases isolate domain ownership inside the local PostgreSQL instance:

- `tickr_market_sim`: Market simulation schema ([000002_market_simulation_schema.up.sql](../../infrastructure/postgres/migrations/market_simulation/000002_market_simulation_schema.up.sql)), seed data ([000003_seed_markets_instruments.up.sql](../../infrastructure/postgres/migrations/market_simulation/000003_seed_markets_instruments.up.sql)), and `30m` candle support ([000004_candles_30m_interval.up.sql](../../infrastructure/postgres/migrations/market_simulation/000004_candles_30m_interval.up.sql)):
  - `markets`, `instruments`, `market_sessions` (owned by `instrument-service`)
  - `simulation_configs`, `simulation_scenarios`, `price_ticks` (range-partitioned by `logical_time`), `candles`, `market_events` (owned by `market-engine` and queried by `market-data-api` / audited by `market-admin-service`)
- `tickr_trading`: User, order, risk, and matching engine schemas:
  - User & account ownership ([000002_user_schema.up.sql](../../infrastructure/postgres/migrations/trading/000002_user_schema.up.sql), `user-service`): `roles`, `users`, `user_roles`, `refresh_tokens`, `user_preferences`, `trading_accounts`.
  - Order & risk ownership ([000003_order_risk_schema.up.sql](../../infrastructure/postgres/migrations/trading/000003_order_risk_schema.up.sql), `order-service`): `orders`, `order_events`, `order_idempotency_keys`, `positions`, `security_reservations`, `order_outbox`.
  - Matching engine ownership ([000004_matching_engine_schema.up.sql](../../infrastructure/postgres/migrations/trading/000004_matching_engine_schema.up.sql), `matching-engine`): `matching_commands`, `trades`, `matching_events`, `order_book_snapshots`, `matching_outbox`.
  - Portfolio & notification ownership ([000005_portfolio_settlement_notifications.up.sql](../../infrastructure/postgres/migrations/trading/000005_portfolio_settlement_notifications.up.sql), `portfolio-service` / `notification-service`): extended `positions` (`total_cost_minor`, `realized_pnl_minor`), `trade_settlements`, `processed_events`, `portfolio_snapshots`, `portfolio_outbox`, `portfolio_reconciliations`, `notifications`, `deadletter_records`.
- `tickr_ledger`: Double-entry ledger schema ([000002_ledger_schema.up.sql](../../infrastructure/postgres/migrations/ledger/000002_ledger_schema.up.sql) and [000003_settlement_proceeds_and_outbox.up.sql](../../infrastructure/postgres/migrations/ledger/000003_settlement_proceeds_and_outbox.up.sql), `ledger-service`): `ledger_accounts` (`SYSTEM_CAPITAL`, `SYSTEM_SETTLEMENT`, `USER_AVAILABLE`, `USER_RESERVED`), `ledger_transactions`, immutable `ledger_entries` (PostgreSQL `UPDATE`/`DELETE` rejection trigger), `fund_reservations`, `settlement_records` (`RESERVATION_DEBIT` and `PROCEEDS_CREDIT`), `ledger_audit`, `reconciliation_runs`, and `ledger_outbox`.

Migrations live under `infrastructure/postgres/migrations/<domain>/`.

## 2. MongoDB (Flexible Document Store)

Database: `tickr_analytics` (owned by C++20 `analytics-service`). Schema-validated collections initialized by [01-init-collections.js](../../infrastructure/mongodb/init/01-init-collections.js):

- `backtest_runs` (downsampled <=500 `equity_curve` samples, trade list, performance metrics)
- `strategy_definitions`
- `simulation_scenarios`
- `analytics_reports`
- `strategy_comparisons`

MongoDB must never own authoritative financial balances, orders, trades, or portfolio positions. `analytics-service` has no write path to PostgreSQL.

## 3. Redis (Cache & Coordination)

Configured via [redis.conf](../../infrastructure/redis/redis.conf) for latest quotes (`tickr:market:quote:{exchange}:{symbol}`), cached order-book snapshots (`tickr:market:orderbook:{exchange}:{symbol}`), rate limiting, WebSocket fan-out, and ephemeral session state. All cached keys require explicit positive TTLs. Redis is never authoritative.

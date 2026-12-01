# Entity-Relationship Overview

Only the main entities are drawn; column lists live in the migrations under `infrastructure/postgres/migrations/`.
Solid relationships are real foreign keys *inside* one database. Dotted ones are **logical references only** (they cross a
database/service boundary, or the table is partitioned/append-only without a constraint) (see [ADR-0002](../adr/0002-database-ownership-boundaries.md)): they are kept consistent by events and
idempotent workflows, never by cross-database constraints.

## `tickr_trading` (users, orders, matching, portfolio, notifications)

```mermaid
erDiagram
  users ||--o{ user_roles : has
  roles ||--o{ user_roles : grants
  users ||--o{ refresh_tokens : owns
  users ||--|| user_preferences : configures
  users ||--o{ trading_accounts : "INR / USD"
  trading_accounts ||--o{ orders : places
  orders ||--o{ order_events : "audit trail"
  users ||--o{ order_idempotency_keys : "dedup (order_id nullable)"
  orders |o--o{ order_idempotency_keys : "first result"
  trading_accounts ||--o{ positions : holds
  trading_accounts ||--o{ security_reservations : "SELL share reservations"
  trading_accounts ||--o{ portfolio_snapshots : valued
  trading_accounts ||..o{ trade_settlements : "settles into (logical)"
  orders }o..o{ matching_commands : "SUBMIT/CANCEL (logical)"
  matching_commands ||..o{ trades : produces
  trades ||..o{ trade_settlements : "settled by (logical)"
  matching_commands ||..o{ order_book_snapshots : "replay base"
  orders ||..o{ order_outbox : "events"
  trades ||..o{ matching_outbox : "events"
  trade_settlements ||..o{ portfolio_outbox : "events"
  users ||..o{ notifications : "receives (logical)"
```

Outbox tables (`order_outbox`, `matching_outbox`, `portfolio_outbox`) hold events written in the **same transaction** as the state change;
a relay publishes them to Kafka (`status: PENDING → PUBLISHED | FAILED`, `retry_count`, `next_attempt_at`). `processed_events`
is the consumer-side dedup table; `deadletter_records` mirrors messages that exhausted retries (`PENDING → REDRIVEN | DISCARDED`).

## `tickr_ledger` (double-entry money)

```mermaid
erDiagram
  ledger_accounts ||--o{ ledger_entries : "debit/credit lines"
  ledger_transactions ||--|{ ledger_entries : "balanced set"
  ledger_transactions ||--o| ledger_transactions : "reversed_transaction_id"
  fund_reservations ||--o{ settlement_records : "settled by"
  ledger_transactions ||--o{ settlement_records : "recorded in"
  ledger_transactions ||..o{ ledger_outbox : "trading.account.updated"
```

`ledger_entries` is immutable (a trigger rejects `UPDATE`/`DELETE`); corrections are compensating transactions. Reconciliation results are
stored in `reconciliation_runs`; sensitive actions in `ledger_audit`.
Invariant exercised by `tests/load/loadtest.mjs`: for every account `available + reserved == total`.

## `tickr_market_sim` (simulation)

```mermaid
erDiagram
  markets ||--o{ instruments : lists
  markets ||--|| market_sessions : "open/close state"
  simulation_scenarios ||--o{ simulation_configs : "active_scenario"
  instruments ||..o{ price_ticks : "partitioned by logical_time (logical)"
  instruments ||..o{ candles : "aggregates (logical)"
  instruments ||..o{ market_events : "shocks, scenario & reset events (logical)"
```

## MongoDB `tickr_analytics`

`strategy_definitions` ← referenced by `backtest_runs.strategy_id`; `strategy_comparisons.ranked_entries[].run_id` → `backtest_runs.run_id`;
`analytics_reports.summary` is a denormalised copy of a run's headline metrics. All documents are scoped by `owner_id` (the gateway-verified user).

# ADR-0008: Event-Driven Settlement, Portfolio Accounting, RabbitMQ Workers, and Recovery

- **Status:** Accepted
- **Date:** 2026-12-02

## Context

Phase 7 integrates matching executions (`matching-engine`), order lifecycle (`order-service`), double-entry financial accounting (`ledger-service`), portfolio positions and P&L (`portfolio-service`), user notifications (`notification-service`), Kafka outbox event distribution, and RabbitMQ background task execution.

## Decision

1. **Idempotent Trade Settlement & Double-Entry Ledger Proceeds**:
   - `ledger-service` exposes `CreditTradeProceeds` alongside `SettleTrade`, crediting `USER_AVAILABLE` from `SYSTEM:SETTLEMENT` in balanced double-entry postings backed by `settlement_records` (`PROCEEDS_CREDIT` vs. `RESERVATION_DEBIT`) and `ledger_outbox` (`trading.account.updated`, `system.audit.events`).
   - `portfolio-service` records `(trade_id, side)` uniqueness in `trade_settlements` in `tickr_trading`. Each BUY or SELL execution leg settles at most once regardless of duplicate Kafka deliveries or replay runs.
   - `order-service` releases unused BUY slippage/price-improvement buffer (`ReservedAmountMinor - CumulativeNotionalMinor`) on `FILLED` / `CANCELLED` / `EXPIRED`, while `portfolio-service` verifies any residual BUY reservation surplus after settling final executed fills so zero cash remains stranded in `USER_RESERVED`.

2. **Exact Cost Basis & Mark-to-Market Valuation (`portfolio-service`)**:
   - Authoritative holdings track cumulative `total_cost_minor` alongside integer `avg_cost_minor` (`total_cost_minor / total_quantity`). Partial SELL executions remove exact proportional cost (`(total_cost_minor * fill_qty) / total_quantity`), recording realized P&L delta cleanly without floating-point arithmetic.
   - Live mark-to-market valuations consume `market.quotes.updated` with `MarketDataService/GetQuote` fallback, storing disposable summary caches in Redis (`TTL=30s`) that are freely deleted or rebuilt from PostgreSQL.

3. **Outbox, Retry, Dead-Letter Routing, & Reconciliation**:
   - Kafka consumers (`pkg/kafka`) execute bounded retries with exponential backoff and route exhausted or invalid payloads to `system.deadletter.events` + `deadletter_records` before committing offsets; shutdown cancellation leaves uncommitted offsets intact for replay.
   - RabbitMQ (`pkg/rabbitmq`) uses durable queues (`notifications.email`, `notifications.push`, `portfolio.snapshots`, `system.reconciliation`, `reports.generate`, `analytics.backfill`), publisher confirms, manual acknowledgements, bounded retries, DLX routing to `<queue>.dlq`, and `RedriveQueue` operational recovery.
   - Startup `RecoverPendingSettlements` and `/api/v1/portfolio/reconcile` (`ReconcilePortfolio` + `LedgerService.Reconcile`) detect and repair interrupted or missing trade settlements and verify `positions.reserved_quantity == SUM(active security_reservations)`.

## Consequences

- Complete order-to-settlement workflows remain ACID within each database boundary without distributed two-phase commit.
- Duplicate events, consumer restarts, transient ledger outages, and Redis restarts recover deterministically without financial drift.

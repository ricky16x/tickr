# ADR-0007: Order Lifecycle State Machine, Risk Isolation, and Actor-Model Matching Engine

- **Status:** Accepted
- **Date:** 2026-12-02

## Context

Phases 5 and 6 introduce order management (`order-service`), pre-trade risk enforcement, fund/security reservation coordination, and a deterministic, crash-recoverable matching engine (`matching-engine`). Concurrency hazards include duplicate client submissions, cancellation vs. execution races, overspending or short-selling beyond settled positions, starvation across instruments, and state drift between the in-memory order book and PostgreSQL after a restart.

## Decision

1. **Order State Machine & Idempotent Coordination (`order-service`)**:
   - Every order follows explicit valid transitions across `PENDING_VALIDATION`, `ACCEPTED`, `OPEN`, `PARTIALLY_FILLED`, `FILLED`, `PENDING_CANCEL`, `CANCELLED`, `REJECTED`, and `EXPIRED`.
   - Terminal states (`FILLED`, `CANCELLED`, `REJECTED`, `EXPIRED`) reject subsequent transitions; `PENDING_CANCEL` still admits a concurrent already-committed fill (`PARTIALLY_FILLED`/`FILLED`) before cancellation is processed.
   - `order_idempotency_keys` atomically claim `(user_id, idempotency_key)` with a SHA-256 request fingerprint (`409 Conflict` on mismatch, replay on `COMPLETED`, `IN_PROGRESS` lock).
   - Risk checks (`internal/risk`) are isolated behind clean `Checker` / reader interfaces (`AccountReader`, `MarketReader`, `BuyingPowerReader`, `SecuritiesReader`) reading PostgreSQL/gRPC directly (never Redis), reserving BUY funds via `LedgerService/ReserveFunds` (with exact unused-cash release via `ReleaseFunds` when filled below limit or cancelled) and SELL shares via row-locked `positions` (`SELECT ... FOR UPDATE`) and `security_reservations` in `tickr_trading`.
   - Transactional outbox (`order_outbox`) publishes `trading.orders.accepted`, `trading.orders.updated`, and `trading.orders.cancelled` to Kafka using `pkg/events.Envelope`.

2. **Per-Instrument Actor Matching & Deterministic Recovery (`matching-engine`)**:
   - Each active instrument (`exchange_id:symbol`) is owned exclusively by a single sequential actor goroutine (`internal/actors`) reading from a bounded inbox channel (`ErrQueueFull` backpressure) and mutating an isolated zero-I/O `orderbook.Book`. Instruments execute concurrently with zero shared book locks.
   - Price-time priority uses integer minor-unit price buckets (`container/list` FIFO queues). At equal prices, real user limit orders (`USER`) take strict priority ahead of synthetic simulation liquidity (`SYNTHETIC_BID` / `SYNTHETIC_ASK`).
   - Stop orders (`STOP_MARKET`, `STOP_LIMIT`) rest in a trigger index and activate sequentially on `PRICE_TICK` evaluation. Each market tick carries the synthetic book generated with it, and the engine installs that book before evaluating stops, so stops never fill against stale quotes (Kafka gives no ordering between separate price and book topics). `MARKET` and `IOC` orders cancel unfilled remainders without resting (`FOK` checks full executable liquidity before filling).
   - Before acknowledging a command (`SUBMIT`, `CANCEL`, `MODIFY`, `EXPIRE`), the actor persists `matching_commands`, `trades`, `matching_events`, `matching_outbox`, and periodic `order_book_snapshots` in a single ACID PostgreSQL transaction (`RollbackLast` if persistence fails or is cancelled on shutdown).
   - Shutdown (`Manager.Close`) cancels in-flight persistence contexts (`context.AfterFunc` + `PersistTimeout`), waits for active actors to drain pending queued callers cleanly without hanging or leaking goroutines.
   - Startup recovery restores the latest verified `order_book_snapshots` row per instrument, replays subsequent ordered `matching_commands`, seeds the command deduplication cache, and checks `Book.VerifyInvariants()`.

## Consequences

- Cross-instrument throughput scales linearly across CPU cores while preserving strict per-instrument determinism and crash replayability.
- Phase 7 (`portfolio-service` and `notification-service`) can consume `trading.trades.executed` and `trading.orders.*` directly without modifying matching internals.

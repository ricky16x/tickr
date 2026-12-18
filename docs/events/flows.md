# Event Flows, Delivery Guarantees and Recovery

Topic/queue inventory is in [README.md](README.md); every message uses the envelope in
[`shared/events/envelope.schema.json`](../../shared/events/envelope.schema.json)
(`event_id`, `event_type`, `event_version`, `aggregate_id`, `event_timestamp`, `correlation_id`, `causation_id?`, `producer_id`, `payload`).

## Producer → consumer map

| Topic | Producer (outbox) | Key | Consumers | Purpose |
|-------|-------------------|-----|-----------|---------|
| `market.price.ticks`, `market.quotes.updated`, `market.orderbook.updated`, `market.candles.generated` | `market-engine` | instrument | `market-data-api` (aggregators, Redis, gRPC stream), `matching-engine` (`market.price.ticks` only: each tick embeds its order `book`, applied before stop orders are evaluated) | live market data |
| `market.scenario.changed`, `market.session.changed` | `market-engine` | exchange | `market-data-api` → gateway `/ws/v1/market` (`status`) | scenario / session transitions |
| `trading.orders.accepted` / `.updated` / `.cancelled` | `order-service` (`order_outbox`) | order | `api-gateway` → `/ws/v1/orders`, `notification-service` | order lifecycle |
| `trading.trades.executed` | `matching-engine` (`matching_outbox`) | instrument | `portfolio-service` (settlement), `api-gateway` → `/ws/v1/portfolio`, `notification-service` | fills |
| `trading.positions.updated` | `portfolio-service` (`portfolio_outbox`) | account | `api-gateway` → `/ws/v1/portfolio` | positions / P&L |
| `trading.account.updated` | `ledger-service` (`ledger_outbox`) | account | `api-gateway` → `/ws/v1/portfolio` | balances |
| `trading.risk.alerts` | `order-service`, `portfolio-service` | user | `api-gateway`, `notification-service` | risk breaches |
| `system.audit.events` | `ledger-service`, `portfolio-service` | aggregate | (audit consumers) | audit trail |
| `system.deadletter.events` | `pkg/kafka` consumers | source topic | operators / `deadletter_records` | exhausted-retry events |

The gateway delivers private events only to sockets of the owning user(s): `user_id`, `buyer_user_id` and `seller_user_id` of the payload.

## Guarantees and how they are achieved

| Concern | Mechanism |
|---------|-----------|
| No lost events | **Transactional outbox**: the event row is committed with the state change; a relay publishes with producer acks and retries (`retry_count`, `next_attempt_at`). A crash between commit and publish only delays the event. |
| Duplicate delivery | **At-least-once + idempotent consumers**: `processed_events` primary key `(consumer_group, event_id)`; `trade_settlements` unique on `(trade_id, side)`; ledger operations carry idempotency keys; order submission is idempotent by `Idempotency-Key` (`order_idempotency_keys`, SHA-256 request fingerprint). |
| Ordering | Kafka partition key = aggregate (instrument/account), consumers process a partition sequentially (`pkg/kafka` sharded workers, manual offset commit after success). Cross-aggregate order is **not** assumed: a SELL fill that overtakes its BUY is rejected (`ApplySellFill` leaves the position untouched), stays `PENDING`, and is retried — property-tested over all 24 orderings in `portfolio-service/internal/domain/replay_test.go`. |
| Poison messages | Kafka: bounded retries then `system.deadletter.events` + `deadletter_records`. RabbitMQ: per-queue retry then DLX `tickr.dlx` → `<queue>.dlq`. Redrive with `pkg/cmd/dlqredrive` (publisher-confirmed before ack). |
| Cache loss | Redis holds only rebuildable data; portfolio/quote caches are repopulated from PostgreSQL / Kafka. |
| Crash recovery | `matching-engine`: snapshot + command-log replay. `portfolio-service`: startup recovery of unsettled trades + on-demand `POST /portfolio/reconcile`. |

## Observability of the pipeline

* Prometheus/Grafana: `kafka_consumergroup_lag` (kafka-exporter), `tickr_kafka_messages_published_total` / `tickr_kafka_publish_errors_total` (services),
  `tickr_outbox_*_pending`, `tickr_settlement_*`, `tickr_deadletter_pending` (postgres-exporter custom queries), `rabbitmq_queue_messages{queue=~".*\.dlq"}`.
* Every envelope carries `correlation_id`; services log it (`correlation_id` field) and propagate W3C trace context through OpenTelemetry where tracing is enabled.

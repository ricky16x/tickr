# Event & Messaging Architecture

> Producer/consumer map, delivery guarantees and recovery: [flows.md](flows.md).

## Kafka (Event Streaming)

Topics pre-created by [init-kafka-topics.sh](../../scripts/init-kafka-topics.sh):

- **Market**: `market.price.ticks`, `market.quotes.updated`, `market.orderbook.updated`, `market.candles.generated`, `market.scenario.changed`, `market.session.changed` (produced by `market-engine`, consumed by `market-data-api` with manual offset commits and dead-letter routing to `system.deadletter.events`)
- **Trading**: `trading.orders.accepted`, `trading.orders.updated`, `trading.orders.cancelled` (`order_outbox`), `trading.trades.executed` (`matching_outbox`, consumed by `portfolio-service` settlement and `/ws/v1/portfolio`), `trading.positions.updated` (`portfolio_outbox`), `trading.risk.alerts` (`order_outbox` / `portfolio_outbox`), `trading.account.updated` (`ledger_outbox`)
- **Infrastructure**: `system.audit.events` (produced by `ledger_outbox` & `portfolio_outbox`), `system.deadletter.events` (routed automatically by `pkg/kafka` consumers on retry exhaustion or decode failure)

All events must conform to [envelope.schema.json](../../shared/events/envelope.schema.json).

## RabbitMQ (Background Task Processing)

Durable exchanges and queues initialized by [init-rabbitmq.sh](../../scripts/init-rabbitmq.sh):

- Exchanges: `tickr.tasks` (topic), `tickr.dlx` (dead-letter topic exchange)
- Queues (each paired with `<queue>.dlq`): `notifications.email`, `notifications.push`, `reports.generate`, `portfolio.snapshots`, `analytics.backfill`, `system.reconciliation`

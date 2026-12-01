# Event & Messaging Architecture

## Kafka (Event Streaming)

Topics pre-created by [init-kafka-topics.sh](../../scripts/init-kafka-topics.sh):

- **Market**: `market.price.ticks`, `market.quotes.updated`, `market.orderbook.updated`, `market.candles.generated`, `market.scenario.changed`, `market.session.changed` (produced by `market-engine`, consumed by `market-data-api` with manual offset commits and dead-letter routing to `system.deadletter.events`)
- **Trading**: `trading.orders.accepted`, `trading.orders.updated`, `trading.orders.cancelled` (produced by `order-service` transactional outbox `order_outbox`, consumed by `api-gateway` for `/ws/v1/orders` streaming), `trading.trades.executed` (produced by `matching-engine` transactional outbox `matching_outbox`, consumed by `order-service` and Phase 7 settlement), `trading.positions.updated`, `trading.risk.alerts`, `trading.account.updated`
- **Infrastructure**: `system.audit.events`, `system.deadletter.events`

All events must conform to [envelope.schema.json](../../shared/events/envelope.schema.json).

## RabbitMQ (Background Task Processing)

Durable exchanges and queues initialized by [init-rabbitmq.sh](../../scripts/init-rabbitmq.sh):

- Exchanges: `tickr.tasks` (topic), `tickr.dlx` (dead-letter topic exchange)
- Queues (each paired with `<queue>.dlq`): `notifications.email`, `notifications.push`, `reports.generate`, `portfolio.snapshots`, `analytics.backfill`, `system.reconciliation`

# Event & Messaging Architecture

## Kafka (Event Streaming)

Topics pre-created by [init-kafka-topics.sh](file:///home/ricky16x/Desktop/tickr/scripts/init-kafka-topics.sh):

- **Market**: `market.price.ticks`, `market.quotes.updated`, `market.orderbook.updated`, `market.candles.generated`, `market.scenario.changed`, `market.session.changed`
- **Trading**: `trading.orders.accepted`, `trading.orders.updated`, `trading.orders.cancelled`, `trading.trades.executed`, `trading.positions.updated`, `trading.risk.alerts`, `trading.account.updated`
- **Infrastructure**: `system.audit.events`, `system.deadletter.events`

All events must conform to [envelope.schema.json](file:///home/ricky16x/Desktop/tickr/shared/events/envelope.schema.json).

## RabbitMQ (Background Task Processing)

Durable exchanges and queues initialized by [init-rabbitmq.sh](file:///home/ricky16x/Desktop/tickr/scripts/init-rabbitmq.sh):

- Exchanges: `tickr.tasks` (topic), `tickr.dlx` (dead-letter topic exchange)
- Queues (each paired with `<queue>.dlq`): `notifications.email`, `notifications.push`, `reports.generate`, `portfolio.snapshots`, `analytics.backfill`, `system.reconciliation`

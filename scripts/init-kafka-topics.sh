#!/usr/bin/env bash
set -euo pipefail

BOOTSTRAP="${KAFKA_BOOTSTRAP_SERVER:-kafka:29092}"

TOPICS=(
  "market.price.ticks:6"
  "market.quotes.updated:6"
  "market.orderbook.updated:6"
  "market.candles.generated:3"
  "market.scenario.changed:1"
  "market.session.changed:1"
  "trading.orders.accepted:6"
  "trading.orders.updated:6"
  "trading.orders.cancelled:6"
  "trading.trades.executed:6"
  "trading.positions.updated:6"
  "trading.risk.alerts:3"
  "trading.account.updated:6"
  "system.audit.events:3"
  "system.deadletter.events:3"
)

echo "Initializing TICKR Kafka topics on ${BOOTSTRAP}..."
for entry in "${TOPICS[@]}"; do
  topic="${entry%%:*}"
  partitions="${entry##*:}"
  /opt/kafka/bin/kafka-topics.sh \
    --bootstrap-server "${BOOTSTRAP}" \
    --create \
    --if-not-exists \
    --topic "${topic}" \
    --partitions "${partitions}" \
    --replication-factor 1
done

echo "Kafka topics ready:"
/opt/kafka/bin/kafka-topics.sh --bootstrap-server "${BOOTSTRAP}" --list | sort

#!/bin/sh
set -eu

HOST="${RABBITMQ_HOST:-rabbitmq}"
PORT="${RABBITMQ_MGMT_PORT:-15672}"
USER="${RABBITMQ_DEFAULT_USER:-tickr}"
PASS="${RABBITMQ_DEFAULT_PASS:-tickr_dev_password}"

rmq_admin() {
  rabbitmqadmin -H "${HOST}" -P "${PORT}" -u "${USER}" -p "${PASS}" "$@"
}

echo "Waiting for RabbitMQ management API on ${HOST}:${PORT}..."
attempts=0
until rmq_admin list vhosts >/dev/null 2>&1; do
  attempts=$((attempts + 1))
  if [ "${attempts}" -ge 30 ]; then
    echo "Timed out waiting for RabbitMQ management API on ${HOST}:${PORT}" >&2
    exit 1
  fi
  sleep 2
done

echo "Declaring TICKR RabbitMQ exchanges and durable queues..."
rmq_admin declare exchange name=tickr.tasks type=topic durable=true
rmq_admin declare exchange name=tickr.dlx type=topic durable=true

for q in \
  notifications.email \
  notifications.push \
  reports.generate \
  portfolio.snapshots \
  analytics.backfill \
  system.reconciliation
do
  dlq="${q}.dlq"
  rmq_admin declare queue name="${dlq}" durable=true
  rmq_admin declare binding source=tickr.dlx destination="${dlq}" routing_key="${q}"

  rmq_admin declare queue name="${q}" durable=true \
    arguments="{\"x-dead-letter-exchange\":\"tickr.dlx\",\"x-dead-letter-routing-key\":\"${q}\"}"
  rmq_admin declare binding source=tickr.tasks destination="${q}" routing_key="${q}"
done

echo "RabbitMQ queues initialized."

#!/usr/bin/env bash
set -euo pipefail

if [ -f .env ]; then
  set -a
  # shellcheck disable=SC1091
  source .env
  set +a
fi

PG_USER="${POSTGRES_USER:-tickr}"
PG_DB="${POSTGRES_DB:-tickr}"
MONGO_USER="${MONGO_INITDB_ROOT_USERNAME:-tickr}"
MONGO_PASS="${MONGO_INITDB_ROOT_PASSWORD:-tickr_dev_password}"
MONGO_DB="${MONGO_DATABASE:-tickr_analytics}"

echo "==> Checking Docker daemon connectivity..."
docker info >/dev/null

echo "==> Waiting for one-shot init containers (kafka-init, rabbitmq-init)..."
for svc in tickr-kafka-init tickr-rabbitmq-init; do
  for _ in $(seq 1 30); do
    status=$(docker inspect -f '{{.State.Status}}' "${svc}" 2>/dev/null || echo "missing")
    if [ "${status}" = "exited" ]; then
      exit_code=$(docker inspect -f '{{.State.ExitCode}}' "${svc}")
      [ "${exit_code}" = "0" ] || { echo "${svc} exited with code ${exit_code}" >&2; exit 1; }
      break
    fi
    sleep 1
  done
done

echo "==> Checking Docker Compose container health..."
docker compose ps

echo "==> Verifying PostgreSQL..."
docker compose exec -T postgres pg_isready -U "${PG_USER}" -d "${PG_DB}"
pg_dbs=$(docker compose exec -T postgres psql -U "${PG_USER}" -d "${PG_DB}" -Atc "SELECT datname FROM pg_database WHERE datistemplate = false;")
for db in tickr_market_sim tickr_trading tickr_ledger; do
  echo "${pg_dbs}" | grep -qx "${db}" || { echo "Missing PostgreSQL database: ${db}" >&2; exit 1; }
done
echo "PostgreSQL databases verified: tickr_market_sim, tickr_trading, tickr_ledger"

echo "==> Verifying MongoDB..."
mongo_cols=$(docker compose exec -T mongodb mongosh --quiet \
  -u "${MONGO_USER}" -p "${MONGO_PASS}" --authenticationDatabase admin \
  --eval "db.getSiblingDB('${MONGO_DB}').getCollectionNames().join('\n')")
for col in backtest_runs strategy_definitions simulation_scenarios analytics_reports strategy_comparisons; do
  echo "${mongo_cols}" | grep -qx "${col}" || { echo "Missing MongoDB collection: ${col}" >&2; exit 1; }
done
echo "MongoDB collections verified in ${MONGO_DB}."

echo "==> Verifying Redis..."
redis_pong=$(docker compose exec -T redis redis-cli ping)
[ "${redis_pong}" = "PONG" ] || { echo "Unexpected Redis ping response: ${redis_pong}" >&2; exit 1; }
echo "Redis PING -> ${redis_pong}"

echo "==> Verifying Kafka..."
kafka_topics=$(docker compose exec -T kafka /opt/kafka/bin/kafka-topics.sh --bootstrap-server localhost:9092 --list | sort)
for topic in \
  market.price.ticks market.quotes.updated market.orderbook.updated \
  market.candles.generated market.scenario.changed market.session.changed \
  trading.orders.accepted trading.orders.updated trading.orders.cancelled \
  trading.trades.executed trading.positions.updated trading.risk.alerts \
  trading.account.updated system.audit.events system.deadletter.events; do
  echo "${kafka_topics}" | grep -qx "${topic}" || { echo "Missing Kafka topic: ${topic}" >&2; exit 1; }
done
echo "Kafka topics verified (15 topics)."

echo "==> Verifying RabbitMQ..."
docker compose exec -T rabbitmq rabbitmq-diagnostics -q ping
rmq_queues=$(docker compose exec -T rabbitmq rabbitmqctl list_queues -q name)
for q in \
  notifications.email notifications.push reports.generate \
  portfolio.snapshots analytics.backfill system.reconciliation; do
  echo "${rmq_queues}" | grep -qx "${q}" || { echo "Missing RabbitMQ queue: ${q}" >&2; exit 1; }
  echo "${rmq_queues}" | grep -qx "${q}.dlq" || { echo "Missing RabbitMQ DLQ: ${q}.dlq" >&2; exit 1; }
done
echo "RabbitMQ durable queues and DLQs verified (12 queues total)."

echo "==> All TICKR Phase 1A infrastructure checks passed."

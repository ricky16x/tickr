# Operations Runbook

Companion to the [local infrastructure runbook](README.md). Covers the full application stack, observability and incident
response. Alert names match `infrastructure/observability/prometheus/rules.yml`.

## 1. Bring the whole system up

### Docker Compose (recommended)

```bash
cp .env.example .env            # JWT_SECRET, ADMIN_API_KEY, ADMIN_JWT_SECRET are required by the app overlay
make app-up                     # infra + migrations + 12 services + web + Prometheus/Grafana/Jaeger
make app-ps                     # wait until every service shows "healthy"
```

| What | URL | Notes |
|------|-----|-------|
| Trading UI | http://localhost:3000 | register an account on `/login`; accounts are funded by the backend |
| API gateway | http://localhost:8080 | REST + `ws://localhost:8080/ws/v1/{market,orders,portfolio}` |
| Grafana | http://localhost:3001 | `admin` / `GRAFANA_ADMIN_PASSWORD` (default `tickr_dev_password`), dashboard *TICKR Platform Overview* |
| Prometheus | http://localhost:9090 | rules + targets |
| Jaeger | http://localhost:16686 | traces (`OTEL_ENABLED=true` by default in the overlay) |
| RabbitMQ UI | http://localhost:15672 | `RABBITMQ_DEFAULT_USER` / `RABBITMQ_DEFAULT_PASS` |

Internal service ports (8081-8091, 9081-9089) are intentionally **not** published; use `docker compose exec` or the web
*Observatory* page. To start the market simulation, open **Admin**, enter `ADMIN_API_KEY`, and press *Start*.

Stop with `make app-down`; wipe all data with `docker compose -f docker-compose.yml -f docker-compose.app.yml down -v`.

### Local Kubernetes (kind)

Requires `docker`, `kind`, `kubectl`.

```bash
make k8s-up      # builds images, creates cluster "tickr" (ports 3000/8080/3001/9090 mapped), applies deployments/k8s/tickr.yaml
kubectl -n tickr get pods -w
make k8s-down
```

`deployments/k8s/tickr.yaml` is generated (`make k8s-generate`) from the SQL migrations, init scripts, Prometheus rules and
Grafana dashboard in this repository so those never drift. Application pods wait for the schema through an init container;
the `migrate`, `kafka-init` and `rabbitmq-init` Jobs retry until infrastructure is ready. The default kind CNI **does not enforce
NetworkPolicy**; install Calico or Cilium if you need the isolation described in `docs/security/audit.md` (F-2).

## 2. Verification commands

```bash
make verify-phase10                          # static: manifests, scripts, JWT/secret guards, out-of-order replay, matching tests
./scripts/verify-phase10.sh bench            # matching-engine throughput benchmark (measured on your machine)
./scripts/verify-phase10.sh integration      # needs `make dev && make migrate`
./scripts/verify-phase10.sh live             # needs `make app-up`: health, Prometheus targets, JSON logs, traces, load + reconcile
./scripts/verify-phase10.sh chaos            # kills matching-engine / portfolio-service / order-service under load
node tests/load/loadtest.mjs --users 50 --orders 100 --concurrency 64   # tune the load profile
```

Every load run writes `tests/load/results/load-<id>.json` with latency percentiles, throughput, replay/idempotency results,
settlement backlog and reconciliation outcome. Quote those numbers, not estimates.

## 3. Alerts and incident playbooks

### service-down
`TickrServiceDown` — a scrape target is failing.
1. `make app-ps` (or `kubectl -n tickr get pods`) to see which container is unhealthy or restarting.
2. `docker compose ... logs --tail=200 <service>`: logs are JSON (`service`, `level`, `time`, `correlation_id`). Look for
   `insecure configuration` (F-1 secret guard when `TICKR_ENV=production`), DSN/connection errors, or migration lag.
3. Dependencies start order is Postgres/Kafka/RabbitMQ -> migrate -> ledger/instrument -> market-engine/data-api/user -> order/matching/portfolio -> gateway. A crash loop in a
   downstream service usually means its upstream is not healthy yet; fix the upstream first.

### 5xx / latency (`TickrHigh5xxRatio`, `TickrHighP95Latency`)
Grafana -> *HTTP 5xx ratio* and *Latency p50/p95/p99*, then trace slow requests in Jaeger by `service`. The gateway fans out to
order/portfolio/analytics; compare each service's own histogram to find the slow hop.

### settlement-lag
`TickrSettlementLag` / `TickrSettlementFailures` — trades executed by `matching-engine` are waiting for ledger settlement.
1. `SELECT status, count(*), min(created_at) FROM trade_settlements GROUP BY 1;` (db `tickr_trading`).
2. Check `ledger-service` health and its logs; `FAILED` rows carry `last_error`.
3. Trigger recovery: sign in and press **Reconcile** on the Portfolio page (or `POST /api/v1/portfolio/reconcile`); the endpoint retries
   unsettled trades (`repair=true` default) and returns `discrepancy_count` / `repaired_count`. Settlement is idempotent, so retries are safe.
4. Confirm the metric `tickr_settlement_oldest_pending_seconds` returns to 0 and `tickr_reconciliation_last_discrepancies` is 0.

### dlq-redrive
`TickrDeadLetterQueueNotEmpty` — a RabbitMQ consumer exhausted its retries (or Kafka routed to `system.deadletter.events`;
rows appear in `deadletter_records` with `status='PENDING'`).
1. Inspect: RabbitMQ UI -> queue `<name>.dlq` -> *Get messages*, and `SELECT source_name, error_message, created_at FROM deadletter_records WHERE status='PENDING';`.
2. Fix the root cause (bad payload, downstream outage), deploy the fix.
3. Redrive (publisher-confirmed; safe to repeat because consumers deduplicate through `processed_events`):
   ```bash
   RABBITMQ_URL=amqp://tickr:<pass>@localhost:5672/ make dlq-redrive          # all six DLQs
   (cd pkg && go run ./cmd/dlqredrive -queue notifications.email -max 50)       # one queue
   ```
4. Poison messages that must be dropped: purge the specific DLQ in the RabbitMQ UI and mark the `deadletter_records` row `DISCARDED`.

### matching-engine crash / restart
Order books live in memory and are rebuilt on start: latest `order_book_snapshots` row + replay of later `matching_commands`
(deterministic; covered by `TestPostgresPersistenceSnapshotsAndDeterministicRecovery`). Expect brief 5xx/`UNAVAILABLE` on order submission while
the container restarts; client retries with the same `Idempotency-Key` return the original order. After recovery run a reconcile and check
`/api/v1/matching/book/{exchange}/{symbol}`. `./scripts/verify-phase10.sh chaos` rehearses this.

### reconciliation drift
`tickr_reconciliation_last_discrepancies > 0`. The reconcile response `details` lists mismatched trades/positions/orders. Run reconcile with repair
(default) once; if drift persists, compare `positions` against `trades`/`trade_settlements` for the account and open an incident — authoritative
state is PostgreSQL, Redis and MongoDB are never sources of truth.

### Kafka consumer lag
`TickrKafkaConsumerLag` (from kafka-exporter). Identify the group (`portfolio-service`, `api-gateway-orders-v1`, `market-data-api`, ...), check that
service's health and logs, and its CPU/memory in Grafana. Lag on `trading.trades.executed` shows up as growing settlement lag.

### Secret rotation
Rotate `JWT_SECRET` (all five token-verifying services + gateway must share it), `ADMIN_API_KEY`, `ADMIN_JWT_SECRET`, then restart:
changing `JWT_SECRET` invalidates all access tokens (users re-login); refresh tokens are stored hashed in PostgreSQL and survive.
With `TICKR_ENV=production` services refuse sample or short (<32 char) secrets.

## 4. Reset to a clean slate
```bash
docker compose -f docker-compose.yml -f docker-compose.app.yml down -v
make app-up
```
The Admin page's *Reset simulation* restarts the market-engine (clock, PRNG seed) and clears its stored price/candle history (`ResetHistory`); it does not touch users, orders, trades or ledger data.

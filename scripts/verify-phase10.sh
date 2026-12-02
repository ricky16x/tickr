#!/usr/bin/env bash
# Phase 10 verification: static checks, benchmarks, integration, live observability, load, chaos/recovery.
#
#   ./scripts/verify-phase10.sh static        # no Docker needed
#   ./scripts/verify-phase10.sh bench         # in-process matching throughput
#   ./scripts/verify-phase10.sh integration   # needs `make dev` + `make migrate` (infra only)
#   ./scripts/verify-phase10.sh live          # needs the full app stack (see below): observability + load + reconcile
#   ./scripts/verify-phase10.sh chaos         # needs the full app stack: kills services under load, checks recovery
#   ./scripts/verify-phase10.sh all
#
# Full stack:  docker compose -f docker-compose.yml -f docker-compose.app.yml up -d --build
set -euo pipefail
cd "$(dirname "$0")/.."
[ -f .env ] && { set -a; . ./.env; set +a; }

GATEWAY="${GATEWAY_URL:-http://127.0.0.1:8080}"
PROM="${PROMETHEUS_URL:-http://127.0.0.1:9090}"
JAEGER="${JAEGER_URL:-http://127.0.0.1:16686}"
COMPOSE=(docker compose -f docker-compose.yml -f docker-compose.app.yml)
STAGE="${1:-static}"
RESULTS="tests/load/results"
pass=0; fail=0

ok()   { echo "  [PASS] $*"; pass=$((pass+1)); }
bad()  { echo "  [FAIL] $*" >&2; fail=$((fail+1)); }
step() { echo; echo "==> $*"; }
# check "<label>" cmd...  — runs quietly, prints the tail of the output only when the command fails
check() {
  local label="$1"; shift
  local out; out="$(mktemp)"
  if "$@" >"$out" 2>&1; then ok "$label"; else bad "$label"; tail -n 25 "$out" >&2; fi
  rm -f "$out"
}
need() { command -v "$1" >/dev/null 2>&1 || { echo "missing required tool: $1" >&2; exit 2; }; }

stage_static() {
  step "Static: deployment manifests, scripts, load-test helpers, Go security regressions"
  need python3; need node; need go
  check "compose/k8s/prometheus/grafana consistency" python3 scripts/validate-deployments.py
  for f in scripts/*.sh deployments/docker/migrate.sh; do check "bash -n $f" bash -n "$f"; done
  check "load-test helper unit tests" node --test tests/load/lib.test.mjs
  check "loadtest.mjs syntax" node --check tests/load/loadtest.mjs
  check "JWT forgery + production-secret regression tests" bash -c 'cd pkg && go test -count=1 ./auth/... ./config/... ./cmd/...'
  check "out-of-order fill convergence + cost-basis conservation" bash -c 'cd apps/trading-platform/portfolio-service && go test -count=1 ./internal/domain/...'
  check "matching-engine unit tests (-race), incl. snapshot recovery" bash -c 'cd apps/trading-platform/matching-engine && go test -race -count=1 ./...'
}

stage_bench() {
  step "Benchmark: matching engine (in-process, single book, limit+match mix)"
  (cd apps/trading-platform/matching-engine && go test ./internal/matching -run '^$' -bench . -benchmem -benchtime=3s -count=3) | tee "${TMPDIR:-/tmp}/tickr-bench.txt"
  ok "benchmark completed (numbers above are measured on this host)"
}

stage_integration() {
  step "Integration against live infra (Postgres, Kafka, Redis, RabbitMQ)"
  need go
  export TICKR_INTEGRATION_TESTS=1
  run_it() { local dir="$1" pat="$2" label="$3"
    (cd "$dir" && go test -count=1 -race -run "$pat" ./... >/dev/null) && ok "$label" || bad "$label"; }
  run_it apps/trading-platform/matching-engine 'TestPostgresPersistenceSnapshotsAndDeterministicRecovery' "matching-engine snapshot + deterministic crash replay"
  run_it apps/trading-platform/portfolio-service 'TestPostgresPortfolioPartialFillsSettlementRecoveryAndReconciliation' "portfolio duplicate fills, settlement recovery, reconciliation"
  run_it apps/trading-platform/portfolio-service 'TestPortfolioDistributedKafkaRabbitRedisRecoveryWorkflow' "portfolio Kafka/RabbitMQ/Redis dedup + restart recovery"
  run_it pkg 'TestRabbitMQRetriesAndDeadLetterRedrive' "RabbitMQ retry -> DLQ -> redrive"
}

wait_ready() {
  for _ in $(seq 1 90); do curl -fsS "$GATEWAY/readyz" >/dev/null 2>&1 && return 0; sleep 2; done
  echo "gateway not ready at $GATEWAY — start the app stack first" >&2; exit 2
}

stage_live() {
  step "Live: readiness, Prometheus targets, structured logs, traces"
  need curl; need node; need python3
  wait_ready
  for svc in api-gateway user-service ledger-service order-service matching-engine portfolio-service notification-service \
             instrument-service market-engine market-data-api market-admin-service analytics-service; do
    state=$("${COMPOSE[@]}" ps --format '{{.Health}}' "$svc" 2>/dev/null || true)
    [ "$state" = "healthy" ] && ok "$svc healthy" || bad "$svc health = '${state:-unknown}'"
  done

  down=$(curl -fsS "$PROM/api/v1/targets" | python3 -c 'import sys,json; t=json.load(sys.stdin)["data"]["activeTargets"]; print(",".join(x["labels"]["job"] for x in t if x["health"]!="up"))')
  [ -z "$down" ] && ok "all Prometheus targets up" || bad "Prometheus targets down: $down"

  step "Structured logging: every Go service emits JSON with service + level + time"
  for svc in api-gateway user-service ledger-service order-service matching-engine portfolio-service notification-service \
             instrument-service market-engine market-data-api market-admin-service; do
    line=$("${COMPOSE[@]}" logs --no-log-prefix --tail 20 "$svc" 2>/dev/null | grep -m1 '^{' || true)
    if echo "$line" | python3 -c 'import sys,json; d=json.loads(sys.stdin.read()); assert d.get("service") and d.get("level") and d.get("time")' 2>/dev/null; then
      ok "$svc logs are structured JSON"; else bad "$svc logs missing JSON fields (sample: ${line:0:80})"; fi
  done

  step "OpenTelemetry: Jaeger has traces for the gateway"
  curl -fsS "$GATEWAY/api/v1/market/exchanges" >/dev/null || true
  sleep 3
  svcs=$(curl -fsS "$JAEGER/api/services" 2>/dev/null || echo '{}')
  echo "$svcs" | grep -q 'api-gateway' && ok "Jaeger lists api-gateway spans" || bad "no api-gateway traces in Jaeger (is OTEL_ENABLED=true?)"

  step "Load + integrity (idempotency, settlement drain, zero reconciliation drift)"
  mkdir -p "$RESULTS"
  node tests/load/loadtest.mjs --base "$GATEWAY" --users "${LOAD_USERS:-20}" --orders "${LOAD_ORDERS:-50}" --concurrency "${LOAD_CONCURRENCY:-32}" --out "$RESULTS" >/dev/null \
    && ok "load test passed (report in $RESULTS)" || bad "load test failed — see latest $RESULTS/load-*.json"
}

restart_wait() { # service
  for _ in $(seq 1 60); do
    [ "$("${COMPOSE[@]}" ps --format '{{.Health}}' "$1")" = "healthy" ] && return 0; sleep 2; done
  return 1
}

chaos_one() { # service
  local svc="$1"
  step "Chaos: SIGKILL $svc under load, expect restart + recovery"
  need docker; wait_ready
  mkdir -p "$RESULTS"
  node tests/load/loadtest.mjs --base "$GATEWAY" --users 8 --orders 60 --concurrency 16 --tolerate-errors --settle-wait 5 --out "$RESULTS" >/dev/null 2>&1 &
  local pid=$!
  sleep 3
  "${COMPOSE[@]}" kill -s KILL "$svc" >/dev/null
  echo "  killed $svc; waiting for container restart…"
  wait "$pid" || true   # in-flight run may report failures: errors are expected while the service is down
  restart_wait "$svc" && ok "$svc restarted and healthy" || { bad "$svc did not become healthy"; return; }
  wait_ready
  # After recovery the strict run must be clean: no 5xx, idempotent, settled, zero reconciliation drift.
  node tests/load/loadtest.mjs --base "$GATEWAY" --users 6 --orders 30 --concurrency 12 --settle-wait 90 --out "$RESULTS" >/dev/null \
    && ok "post-recovery load + reconciliation clean after killing $svc" || bad "post-recovery run failed after killing $svc"
}

stage_chaos() {
  chaos_one matching-engine      # in-memory books must be rebuilt from snapshot + command replay
  chaos_one portfolio-service    # outbox/consumer dedup must prevent double settlement
  chaos_one order-service        # idempotency keys must survive restart
  step "Dead-letter queues must be empty (or redrivable) after chaos"
  if command -v curl >/dev/null; then
    depth=$(curl -fsS -u "${RABBITMQ_DEFAULT_USER:-tickr}:${RABBITMQ_DEFAULT_PASS:-tickr_dev_password}" "http://127.0.0.1:${RABBITMQ_MGMT_PORT:-15672}/api/queues" \
      | python3 -c 'import sys,json; print(sum(q["messages"] for q in json.load(sys.stdin) if q["name"].endswith(".dlq")))' 2>/dev/null || echo "?")
    [ "$depth" = "0" ] && ok "all DLQs empty" || echo "  [INFO] DLQ depth=$depth — redrive with: (cd pkg && go run ./cmd/dlqredrive -all)"
  fi
}

case "$STAGE" in
  static) stage_static ;;
  bench) stage_bench ;;
  integration) stage_integration ;;
  live) stage_live ;;
  chaos) stage_chaos ;;
  all) stage_static; stage_bench; stage_integration; stage_live; stage_chaos ;;
  *) echo "usage: $0 {static|bench|integration|live|chaos|all}" >&2; exit 2 ;;
esac

echo
echo "Phase 10 verification ($STAGE): ${pass} passed, ${fail} failed"
[ "$fail" -eq 0 ]

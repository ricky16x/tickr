#!/usr/bin/env bash
set -euo pipefail

if [ -f .env ]; then
  set -a
  # shellcheck disable=SC1091
  source .env
  set +a
fi

TMP_DIR=$(mktemp -d)
PIDS=()

cleanup() {
  for pid in "${PIDS[@]:-}"; do
    if kill -0 "${pid}" 2>/dev/null; then
      kill -TERM "${pid}" 2>/dev/null || true
      wait "${pid}" 2>/dev/null || true
    fi
  done
  rm -rf "${TMP_DIR}"
}
trap cleanup EXIT

echo "==> Building Market Simulation services..."
(cd apps/market-simulation/instrument-service && go build -o "${TMP_DIR}/instrument-service" ./cmd/server)
(cd apps/market-simulation/market-engine && go build -o "${TMP_DIR}/market-engine" ./cmd/server)
(cd apps/market-simulation/market-data-api && go build -o "${TMP_DIR}/market-data-api" ./cmd/server)
(cd apps/market-simulation/market-admin-service && go build -o "${TMP_DIR}/market-admin-service" ./cmd/server)

echo "==> Starting all 4 Market Simulation services..."
"${TMP_DIR}/instrument-service" >"${TMP_DIR}/instrument.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/market-engine" >"${TMP_DIR}/engine.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/market-data-api" >"${TMP_DIR}/data-api.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/market-admin-service" >"${TMP_DIR}/admin.log" 2>&1 & PIDS+=($!)

for port in 8081 8082 8083 8084; do
  ready=0
  for _ in $(seq 1 30); do
    if curl -fsS "http://127.0.0.1:${port}/readyz" >/dev/null 2>&1; then
      ready=1
      break
    fi
    sleep 0.5
  done
  if [ "${ready}" -ne 1 ]; then
    echo "Service on port ${port} failed readiness check" >&2
    tail -n 30 "${TMP_DIR}"/*.log >&2
    exit 1
  fi
done
echo "==> All 4 services passed /readyz"

echo "==> Verifying admin endpoint rejects unauthenticated call (401)..."
unauth_code=$(curl -s -o /dev/null -w "%{http_code}" -X POST "http://127.0.0.1:8084/api/v1/admin/simulation/start")
[ "${unauth_code}" = "401" ] || { echo "Expected 401, got ${unauth_code}" >&2; exit 1; }

API_KEY="${ADMIN_API_KEY:-tickr_local_admin_key}"
echo "==> Starting simulation via market-admin-service..."
curl -fsS -H "X-Admin-API-Key: ${API_KEY}" -X POST "http://127.0.0.1:8084/api/v1/admin/simulation/start" | grep -q '"RUNNING"'
sleep 1.2

echo "==> Switching scenario to BULL_MARKET and applying shock..."
curl -fsS -H "X-Admin-API-Key: ${API_KEY}" -X POST "http://127.0.0.1:8084/api/v1/admin/simulation/scenario" \
  -d '{"scenario":"BULL_MARKET"}' | grep -q '"BULL_MARKET"'
curl -fsS -H "X-Admin-API-Key: ${API_KEY}" -X POST "http://127.0.0.1:8084/api/v1/admin/simulation/shock" \
  -d '{"exchange_id":"NSE-SIM","symbol":"RELIANCE","shock_bps":250,"reason":"e2e-verify"}' | grep -q '"affected_instruments":1'
sleep 0.8

echo "==> Querying market-data-api endpoints..."
curl -fsS "http://127.0.0.1:8083/api/v1/market/exchanges" | grep -q '"NSE-SIM"'
curl -fsS "http://127.0.0.1:8083/api/v1/market/instruments?exchange=US-SIM" | grep -q '"NVDA"'
curl -fsS "http://127.0.0.1:8083/api/v1/market/quotes/RELIANCE" | grep -q '"last_price"'
curl -fsS "http://127.0.0.1:8083/api/v1/market/quotes/RELIANCE/history?limit=5" | grep -q '"quotes"'
curl -fsS "http://127.0.0.1:8083/api/v1/market/candles/RELIANCE?interval=1m&limit=5" | grep -q '"candles"'
curl -fsS "http://127.0.0.1:8083/api/v1/market/orderbook/AAPL?depth=5" | grep -q '"is_synthetic":true'
curl -fsS "http://127.0.0.1:8083/api/v1/market/sessions" | grep -q '"Asia/Kolkata"'

echo "==> Resetting simulation state cleanly..."
curl -fsS -H "X-Admin-API-Key: ${API_KEY}" -X POST "http://127.0.0.1:8084/api/v1/admin/simulation/reset" -d '{}' | grep -q '"STOPPED"'

echo "==> Phase 2 end-to-end Market Simulation verification passed."

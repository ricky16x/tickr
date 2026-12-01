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
  local rc=$?
  if [ "${rc}" -ne 0 ]; then
    echo "==> verify-phase8.sh failed (exit=${rc}); recent logs:" >&2
    tail -n 20 "${TMP_DIR}"/*.log >&2 || true
  fi
  for pid in "${PIDS[@]:-}"; do
    if kill -0 "${pid}" 2>/dev/null; then
      kill -TERM "${pid}" 2>/dev/null || true
      wait "${pid}" 2>/dev/null || true
    fi
  done
  rm -rf "${TMP_DIR}"
}
trap cleanup EXIT

echo "==> Building Phase 2-4 + Gateway Go services and C++20 analytics_service..."
(cd apps/market-simulation/instrument-service && go build -o "${TMP_DIR}/instrument-service" ./cmd/server)
(cd apps/market-simulation/market-engine && go build -o "${TMP_DIR}/market-engine" ./cmd/server)
(cd apps/market-simulation/market-data-api && go build -o "${TMP_DIR}/market-data-api" ./cmd/server)
(cd apps/market-simulation/market-admin-service && go build -o "${TMP_DIR}/market-admin-service" ./cmd/server)
(cd apps/trading-platform/ledger-service && go build -o "${TMP_DIR}/ledger-service" ./cmd/server)
(cd apps/trading-platform/user-service && go build -o "${TMP_DIR}/user-service" ./cmd/server)
(cd apps/trading-platform/api-gateway && go build -o "${TMP_DIR}/api-gateway" ./cmd/server)
cmake --build apps/analytics-service/build --target analytics_service >/dev/null

echo "==> Starting Go services + C++20 analytics_service..."
"${TMP_DIR}/instrument-service" >"${TMP_DIR}/instrument.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/market-engine" >"${TMP_DIR}/engine.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/market-data-api" >"${TMP_DIR}/data-api.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/market-admin-service" >"${TMP_DIR}/admin.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/ledger-service" >"${TMP_DIR}/ledger.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/user-service" >"${TMP_DIR}/user.log" 2>&1 & PIDS+=($!)
./apps/analytics-service/build/analytics_service >"${TMP_DIR}/analytics.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/api-gateway" >"${TMP_DIR}/gateway.log" 2>&1 & PIDS+=($!)

for port in 8081 8082 8083 8084 8086 8085 8091 8080; do
  ready=0
  for _ in $(seq 1 40); do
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
echo "==> All 8 services passed /readyz (including C++20 analytics_service on :8091)"

API_KEY="${ADMIN_API_KEY:-tickr_local_admin_key}"
echo "==> Resetting and starting synthetic market simulation to generate live candles..."
curl -fsS -H "X-Admin-API-Key: ${API_KEY}" -X POST "http://127.0.0.1:8084/api/v1/admin/simulation/reset" >/dev/null
curl -fsS -H "X-Admin-API-Key: ${API_KEY}" -X POST "http://127.0.0.1:8084/api/v1/admin/simulation/start" | grep -q '"RUNNING"'
curl -fsS -H "X-Admin-API-Key: ${API_KEY}" -H "Content-Type: application/json" -X PUT \
  -d '{"speed_multiplier":60.0}' "http://127.0.0.1:8084/api/v1/admin/simulation/speed" >/dev/null
sleep 4

CANDLES_OK=0
LAST_CJ=""
for attempt in $(seq 1 20); do
  LAST_CJ=$(curl -sS "http://127.0.0.1:8080/api/v1/market/candles/RELIANCE?interval=1m&limit=$((40 + attempt))" || true)
  if node -e 'const d=JSON.parse(process.argv[1]); if ((d.candles||[]).length >= 3) process.exit(0); process.exit(1);' "${LAST_CJ}" 2>/dev/null; then
    CANDLES_OK=1
    break
  fi
  sleep 0.5
done
if [ "${CANDLES_OK}" -ne 1 ]; then
  echo "Expected >=3 RELIANCE 1m candles, last response: ${LAST_CJ}" >&2
  exit 1
fi

echo "==> Verifying unauthenticated /api/v1/analytics/* rejects 401 via api-gateway..."
[ "$(curl -s -o /dev/null -w "%{http_code}" "http://127.0.0.1:8080/api/v1/analytics/backtests")" = "401" ]
[ "$(curl -s -o /dev/null -w "%{http_code}" -X POST "http://127.0.0.1:8080/api/v1/analytics/indicators" -H "Content-Type: application/json" -d '{"symbol":"RELIANCE"}')" = "401" ]

RUN_ID="$(date +%s%N)"
REG_A=$(curl -fsS -X POST "http://127.0.0.1:8080/api/v1/auth/register" \
  -H "Content-Type: application/json" \
  -d "{\"email\":\"p8-a-${RUN_ID}@tickr.dev\",\"display_name\":\"Phase8 Quant\",\"password\":\"StrongPass!2026\"}")
REG_B=$(curl -fsS -X POST "http://127.0.0.1:8080/api/v1/auth/register" \
  -H "Content-Type: application/json" \
  -d "{\"email\":\"p8-b-${RUN_ID}@tickr.dev\",\"display_name\":\"Phase8 Other\",\"password\":\"StrongPass!2026\"}")

TOKEN_A=$(node -e "process.stdout.write(JSON.parse(process.argv[1]).access_token);" "${REG_A}")
TOKEN_B=$(node -e "process.stdout.write(JSON.parse(process.argv[1]).access_token);" "${REG_B}")
USER_A=$(node -e "process.stdout.write(JSON.parse(process.argv[1]).user.id);" "${REG_A}")

echo "==> Computing technical indicators, risk metrics & regime from live market-data-api candles via api-gateway..."
IND=$(curl -fsS -H "Authorization: Bearer ${TOKEN_A}" -H "Content-Type: application/json" -X POST \
  -d '{"symbol":"RELIANCE","interval":"1m","limit":100,"sma_period":2,"ema_period":2,"rsi_period":2}' \
  "http://127.0.0.1:8080/api/v1/analytics/indicators")
node -e '
const r = JSON.parse(process.argv[1]);
if (r.count < 3 || !Array.isArray(r.sma) || !Array.isArray(r.rsi) || !Array.isArray(r.macd) || !Array.isArray(r.bollinger)) {
  console.error("Invalid indicator payload", r); process.exit(1);
}
' "${IND}"

RISK=$(curl -fsS -H "Authorization: Bearer ${TOKEN_A}" -H "Content-Type: application/json" -X POST \
  -d '{"symbol":"RELIANCE","interval":"1m","limit":100}' \
  "http://127.0.0.1:8080/api/v1/analytics/risk")
node -e '
const r = JSON.parse(process.argv[1]);
if (typeof r.sharpe_ratio !== "number" || typeof r.max_drawdown_pct !== "number" || typeof r.value_at_risk_pct !== "number") {
  console.error("Invalid risk payload", r); process.exit(1);
}
' "${RISK}"

REGIME=$(curl -fsS -H "Authorization: Bearer ${TOKEN_A}" -H "Content-Type: application/json" -X POST \
  -d '{"symbol":"RELIANCE","interval":"1m","limit":100}' \
  "http://127.0.0.1:8080/api/v1/analytics/regime")
node -e '
const r = JSON.parse(process.argv[1]);
if (!r.regime || !r.trend) { console.error("Invalid regime payload", r); process.exit(1); }
' "${REGIME}"

echo "==> Creating strategy definition in MongoDB and checking user isolation..."
STRAT=$(curl -fsS -H "Authorization: Bearer ${TOKEN_A}" -H "Content-Type: application/json" -X POST \
  -d '{"name":"E2E EMA Cross","strategy_type":"MA_CROSSOVER","fast_period":3,"slow_period":8,"use_ema":true}' \
  "http://127.0.0.1:8080/api/v1/analytics/strategies")
STRAT_ID=$(node -e "process.stdout.write(JSON.parse(process.argv[1]).strategy_id);" "${STRAT}")

STRAT_LIST_B=$(curl -fsS -H "Authorization: Bearer ${TOKEN_B}" "http://127.0.0.1:8080/api/v1/analytics/strategies")
node -e '
const d = JSON.parse(process.argv[1]);
if ((d.strategies||[]).some(s => s.strategy_id === process.argv[2])) {
  console.error("Cross-user strategy isolation breach"); process.exit(1);
}
' "${STRAT_LIST_B}" "${STRAT_ID}"

echo "==> Running two backtests, verifying MongoDB persistence, reports & strategy comparison..."
SAMPLE_CANDLES='[
  {"timestamp":"t01","close":100},{"timestamp":"t02","close":99},{"timestamp":"t03","close":98},
  {"timestamp":"t04","close":96},{"timestamp":"t05","close":95},{"timestamp":"t06","close":97},
  {"timestamp":"t07","close":101},{"timestamp":"t08","close":106},{"timestamp":"t09","close":112},
  {"timestamp":"t10","close":118},{"timestamp":"t11","close":115},{"timestamp":"t12","close":110},
  {"timestamp":"t13","close":104},{"timestamp":"t14","close":99},{"timestamp":"t15","close":95},
  {"timestamp":"t16","close":97},{"timestamp":"t17","close":103},{"timestamp":"t18","close":109}
]'

BT1=$(curl -fsS -H "Authorization: Bearer ${TOKEN_A}" -H "Content-Type: application/json" -X POST \
  -d "{\"symbol\":\"RELIANCE\",\"exchange_id\":\"NSE-SIM\",\"strategy_id\":\"${STRAT_ID}\",\"strategy_type\":\"MA_CROSSOVER\",\"fast_period\":2,\"slow_period\":5,\"use_ema\":true,\"candles\":${SAMPLE_CANDLES}}" \
  "http://127.0.0.1:8080/api/v1/analytics/backtests")
BT2=$(curl -fsS -H "Authorization: Bearer ${TOKEN_A}" -H "Content-Type: application/json" -X POST \
  -d "{\"symbol\":\"TCS\",\"exchange_id\":\"NSE-SIM\",\"strategy_type\":\"RSI_MEAN_REVERSION\",\"rsi_period\":3,\"rsi_oversold\":40,\"rsi_overbought\":65,\"candles\":${SAMPLE_CANDLES}}" \
  "http://127.0.0.1:8080/api/v1/analytics/backtests")

RUN1=$(node -e "process.stdout.write(JSON.parse(process.argv[1]).run_id);" "${BT1}")
RUN2=$(node -e "process.stdout.write(JSON.parse(process.argv[1]).run_id);" "${BT2}")
echo "    -> Persisted backtest runs: ${RUN1}, ${RUN2}"

[ "$(curl -s -o /dev/null -w "%{http_code}" -H "Authorization: Bearer ${TOKEN_B}" "http://127.0.0.1:8080/api/v1/analytics/backtests/${RUN1}")" = "404" ]
curl -fsS -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/analytics/backtests/${RUN1}" | grep -q "${RUN1}"

CMP=$(curl -fsS -H "Authorization: Bearer ${TOKEN_A}" -H "Content-Type: application/json" -X POST \
  -d "{\"run_ids\":[\"${RUN1}\",\"${RUN2}\"]}" \
  "http://127.0.0.1:8080/api/v1/analytics/comparisons")
node -e '
const c = JSON.parse(process.argv[1]);
if (!c.best_run_id || (c.ranked_entries||[]).length !== 2) {
  console.error("Invalid strategy comparison", c); process.exit(1);
}
' "${CMP}"

RPTS=$(curl -fsS -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/analytics/reports")
node -e '
const r = JSON.parse(process.argv[1]);
if ((r.reports||[]).length < 2) { console.error("Expected persisted analytics reports", r); process.exit(1); }
' "${RPTS}"

SCEN=$(curl -fsS -H "Authorization: Bearer ${TOKEN_A}" -H "Content-Type: application/json" -X POST \
  -d '{"name":"E2E Volatility Regime","regime":"HIGH_VOLATILITY","symbol":"RELIANCE","volatility_annualized_pct":45.0}' \
  "http://127.0.0.1:8080/api/v1/analytics/scenarios")
node -e 'const s = JSON.parse(process.argv[1]); if (!s.scenario_id) process.exit(1);' "${SCEN}"

curl -fsS "http://127.0.0.1:8091/metrics" | grep -q "analytics_backtests_executed_total 2"

echo "==> Resetting simulation state cleanly..."
curl -fsS -H "X-Admin-API-Key: ${API_KEY}" -X POST "http://127.0.0.1:8084/api/v1/admin/simulation/reset" >/dev/null
echo "PHASE 8 END-TO-END VERIFICATION PASSED (user=${USER_A})"

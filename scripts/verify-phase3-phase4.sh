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

echo "==> Building Phase 2, 3, and 4 Go services..."
(cd apps/market-simulation/instrument-service && go build -o "${TMP_DIR}/instrument-service" ./cmd/server)
(cd apps/market-simulation/market-engine && go build -o "${TMP_DIR}/market-engine" ./cmd/server)
(cd apps/market-simulation/market-data-api && go build -o "${TMP_DIR}/market-data-api" ./cmd/server)
(cd apps/market-simulation/market-admin-service && go build -o "${TMP_DIR}/market-admin-service" ./cmd/server)
(cd apps/trading-platform/ledger-service && go build -o "${TMP_DIR}/ledger-service" ./cmd/server)
(cd apps/trading-platform/user-service && go build -o "${TMP_DIR}/user-service" ./cmd/server)
(cd apps/trading-platform/api-gateway && go build -o "${TMP_DIR}/api-gateway" ./cmd/server)

echo "==> Starting all 7 services..."
"${TMP_DIR}/instrument-service" >"${TMP_DIR}/instrument.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/market-engine" >"${TMP_DIR}/engine.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/market-data-api" >"${TMP_DIR}/data-api.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/market-admin-service" >"${TMP_DIR}/admin.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/ledger-service" >"${TMP_DIR}/ledger.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/user-service" >"${TMP_DIR}/user.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/api-gateway" >"${TMP_DIR}/gateway.log" 2>&1 & PIDS+=($!)

for port in 8081 8082 8083 8084 8086 8085 8080; do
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
echo "==> All 7 services passed /readyz"

API_KEY="${ADMIN_API_KEY:-tickr_local_admin_key}"
echo "==> Starting synthetic market simulation..."
curl -fsS -H "X-Admin-API-Key: ${API_KEY}" -X POST "http://127.0.0.1:8084/api/v1/admin/simulation/start" | grep -q '"RUNNING"'
sleep 1.5

echo "==> Verifying market data routes via api-gateway..."
curl -fsS "http://127.0.0.1:8080/api/v1/market/quotes/RELIANCE" | grep -q '"last_price"'
curl -fsS "http://127.0.0.1:8080/api/v1/market/candles/RELIANCE?interval=30m&limit=5" | grep -q '"candles"'

echo "==> Verifying protected routes reject unauthenticated calls (401)..."
[ "$(curl -s -o /dev/null -w "%{http_code}" "http://127.0.0.1:8080/api/v1/account/balance")" = "401" ]
[ "$(curl -s -o /dev/null -w "%{http_code}" "http://127.0.0.1:8080/api/v1/users/me")" = "401" ]

RUN_ID="$(date +%s%N)"
EMAIL_A="e2e-a-${RUN_ID}@tickr.dev"
EMAIL_B="e2e-b-${RUN_ID}@tickr.dev"

echo "==> Registering users and provisioning initial ledger balances via api-gateway..."
REG_A=$(curl -fsS -X POST "http://127.0.0.1:8080/api/v1/auth/register" \
  -H "Content-Type: application/json" \
  -d "{\"email\":\"${EMAIL_A}\",\"display_name\":\"Trader Alpha\",\"password\":\"StrongPass!2026\"}")
REG_B=$(curl -fsS -X POST "http://127.0.0.1:8080/api/v1/auth/register" \
  -H "Content-Type: application/json" \
  -d "{\"email\":\"${EMAIL_B}\",\"display_name\":\"Trader Beta\",\"password\":\"StrongPass!2026\"}")

TOKEN_A=$(node -e "const d=JSON.parse(process.argv[1]); process.stdout.write(d.access_token);" "${REG_A}")
REFRESH_A=$(node -e "const d=JSON.parse(process.argv[1]); process.stdout.write(d.refresh_token);" "${REG_A}")
USER_A=$(node -e "const d=JSON.parse(process.argv[1]); process.stdout.write(d.user.id);" "${REG_A}")
USER_B=$(node -e "const d=JSON.parse(process.argv[1]); process.stdout.write(d.user.id);" "${REG_B}")

echo "==> Verifying /api/v1/users/me and /api/v1/account/balance user isolation..."
ME_A=$(curl -fsS -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/users/me")
echo "${ME_A}" | grep -q "${EMAIL_A}"
if echo "${ME_A}" | grep -q "password_hash"; then
  echo "password_hash leaked in /users/me" >&2
  exit 1
fi

BAL_A=$(curl -fsS -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/account/balance?user_id=${USER_B}")
node -e '
const b = JSON.parse(process.argv[1]);
if (b.user_id !== process.argv[2]) { throw new Error("user_id mismatch: " + b.user_id); }
const inr = b.accounts.find(a => a.currency === "INR");
const usd = b.accounts.find(a => a.currency === "USD");
if (!inr || inr.available !== "100000.00") { throw new Error("unexpected INR balance: " + JSON.stringify(inr)); }
if (!usd || usd.available !== "10000.00") { throw new Error("unexpected USD balance: " + JSON.stringify(usd)); }
' "${BAL_A}" "${USER_A}"

echo "==> Verifying live /ws/v1/market streaming and protected channel authorization..."
cat >"${TMP_DIR}/ws_check.go" <<'EOF'
package main

import (
	"fmt"
	"os"
	"time"

	"github.com/gorilla/websocket"
)

func main() {
	wsURL := "ws://127.0.0.1:8080/ws/v1/market"
	token := os.Getenv("WS_TOKEN")

	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		panic(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(8 * time.Second))

	var ack map[string]any
	if err := conn.ReadJSON(&ack); err != nil || ack["type"] != "connection.ack" {
		panic(fmt.Sprintf("bad ack: %+v err=%v", ack, err))
	}

	if err := conn.WriteJSON(map[string]any{
		"action":   "subscribe",
		"channels": []string{"account"},
	}); err != nil {
		panic(err)
	}
	var errEv map[string]any
	if err := conn.ReadJSON(&errEv); err != nil || errEv["type"] != "error" {
		panic(fmt.Sprintf("expected error on unauth account subscribe, got %+v err=%v", errEv, err))
	}

	if err := conn.WriteJSON(map[string]any{
		"action":      "subscribe",
		"channels":    []string{"quotes"},
		"instruments": []string{"RELIANCE"},
	}); err != nil {
		panic(err)
	}

	gotQuote := false
	for i := 0; i < 20; i++ {
		var ev map[string]any
		if err := conn.ReadJSON(&ev); err != nil {
			panic(err)
		}
		if ev["type"] == "quote.updated" {
			gotQuote = true
			break
		}
	}
	if !gotQuote {
		panic("did not receive live quote.updated event over WS")
	}

	authConn, _, err := websocket.DefaultDialer.Dial(wsURL+"?token="+token, nil)
	if err != nil {
		panic(err)
	}
	defer authConn.Close()
	_ = authConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_ = authConn.ReadJSON(&ack)
	if err := authConn.WriteJSON(map[string]any{
		"action":   "subscribe",
		"channels": []string{"account"},
	}); err != nil {
		panic(err)
	}
	var subAck map[string]any
	if err := authConn.ReadJSON(&subAck); err != nil || subAck["type"] != "subscription.updated" {
		panic(fmt.Sprintf("expected subscription.updated for auth account channel, got %+v err=%v", subAck, err))
	}
}
EOF
(cd apps/trading-platform/api-gateway && WS_TOKEN="${TOKEN_A}" go run "${TMP_DIR}/ws_check.go")

echo "==> Verifying refresh rotation and logout revocation..."
REF=$(curl -fsS -X POST "http://127.0.0.1:8080/api/v1/auth/refresh" \
  -H "Content-Type: application/json" \
  -d "{\"refresh_token\":\"${REFRESH_A}\"}")
NEW_REFRESH=$(node -e "const d=JSON.parse(process.argv[1]); process.stdout.write(d.refresh_token);" "${REF}")
[ "$(curl -s -o /dev/null -w "%{http_code}" -X POST "http://127.0.0.1:8080/api/v1/auth/refresh" -H "Content-Type: application/json" -d "{\"refresh_token\":\"${REFRESH_A}\"}")" = "401" ]

curl -fsS -X POST "http://127.0.0.1:8080/api/v1/auth/logout" \
  -H "Content-Type: application/json" \
  -d "{\"refresh_token\":\"${NEW_REFRESH}\"}" | grep -q '"logged_out"'
[ "$(curl -s -o /dev/null -w "%{http_code}" -X POST "http://127.0.0.1:8080/api/v1/auth/refresh" -H "Content-Type: application/json" -d "{\"refresh_token\":\"${NEW_REFRESH}\"}")" = "401" ]

echo "==> Resetting simulation state cleanly..."
curl -fsS -H "X-Admin-API-Key: ${API_KEY}" -X POST "http://127.0.0.1:8084/api/v1/admin/simulation/reset" -d '{}' | grep -q '"STOPPED"'

echo "==> Phase 3 + Phase 4 end-to-end verification passed."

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

echo "==> Building all 9 Phase 2-6 Go services..."
(cd apps/market-simulation/instrument-service && go build -o "${TMP_DIR}/instrument-service" ./cmd/server)
(cd apps/market-simulation/market-engine && go build -o "${TMP_DIR}/market-engine" ./cmd/server)
(cd apps/market-simulation/market-data-api && go build -o "${TMP_DIR}/market-data-api" ./cmd/server)
(cd apps/market-simulation/market-admin-service && go build -o "${TMP_DIR}/market-admin-service" ./cmd/server)
(cd apps/trading-platform/ledger-service && go build -o "${TMP_DIR}/ledger-service" ./cmd/server)
(cd apps/trading-platform/user-service && go build -o "${TMP_DIR}/user-service" ./cmd/server)
(cd apps/trading-platform/matching-engine && go build -o "${TMP_DIR}/matching-engine" ./cmd/server)
(cd apps/trading-platform/order-service && go build -o "${TMP_DIR}/order-service" ./cmd/server)
(cd apps/trading-platform/api-gateway && go build -o "${TMP_DIR}/api-gateway" ./cmd/server)

echo "==> Starting all 9 services..."
"${TMP_DIR}/instrument-service" >"${TMP_DIR}/instrument.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/market-engine" >"${TMP_DIR}/engine.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/market-data-api" >"${TMP_DIR}/data-api.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/market-admin-service" >"${TMP_DIR}/admin.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/ledger-service" >"${TMP_DIR}/ledger.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/user-service" >"${TMP_DIR}/user.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/matching-engine" >"${TMP_DIR}/matching.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/order-service" >"${TMP_DIR}/order.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/api-gateway" >"${TMP_DIR}/gateway.log" 2>&1 & PIDS+=($!)

for port in 8081 8082 8083 8084 8086 8085 8088 8087 8080; do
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
echo "==> All 9 services passed /readyz"

API_KEY="${ADMIN_API_KEY:-tickr_local_admin_key}"
echo "==> Starting synthetic market simulation..."
curl -fsS -H "X-Admin-API-Key: ${API_KEY}" -X POST "http://127.0.0.1:8084/api/v1/admin/simulation/start" | grep -q '"RUNNING"'
sleep 2

echo "==> Verifying matching-engine synthetic book population via api-gateway..."
BOOK_OK=0
for _ in $(seq 1 20); do
  BOOK_JSON=$(curl -fsS "http://127.0.0.1:8080/api/v1/matching/book/NSE-SIM/TCS?depth=5" || true)
  if node -e 'const b=JSON.parse(process.argv[1]); if ((b.bids||[]).length>0 && (b.asks||[]).length>0) process.exit(0); process.exit(1);' "${BOOK_JSON}" 2>/dev/null; then
    BOOK_OK=1
    break
  fi
  sleep 0.5
done
if [ "${BOOK_OK}" -ne 1 ]; then
  echo "Matching engine never populated synthetic order book for NSE-SIM:TCS" >&2
  tail -n 30 "${TMP_DIR}/matching.log" >&2
  exit 1
fi

echo "==> Verifying unauthenticated order endpoints fail with 401..."
[ "$(curl -s -o /dev/null -w "%{http_code}" "http://127.0.0.1:8080/api/v1/orders")" = "401" ]
[ "$(curl -s -o /dev/null -w "%{http_code}" -X POST "http://127.0.0.1:8080/api/v1/orders" -H "Content-Type: application/json" -d '{}')" = "401" ]

RUN_ID="$(date +%s%N)"
EMAIL_A="p56-a-${RUN_ID}@tickr.dev"
EMAIL_B="p56-b-${RUN_ID}@tickr.dev"

echo "==> Registering two traders via api-gateway..."
REG_A=$(curl -fsS -X POST "http://127.0.0.1:8080/api/v1/auth/register" \
  -H "Content-Type: application/json" \
  -d "{\"email\":\"${EMAIL_A}\",\"display_name\":\"Order Trader A\",\"password\":\"StrongPass!2026\"}")
REG_B=$(curl -fsS -X POST "http://127.0.0.1:8080/api/v1/auth/register" \
  -H "Content-Type: application/json" \
  -d "{\"email\":\"${EMAIL_B}\",\"display_name\":\"Order Trader B\",\"password\":\"StrongPass!2026\"}")

TOKEN_A=$(node -e "const d=JSON.parse(process.argv[1]); process.stdout.write(d.access_token);" "${REG_A}")
USER_A=$(node -e "const d=JSON.parse(process.argv[1]); process.stdout.write(d.user.id);" "${REG_A}")
TOKEN_B=$(node -e "const d=JSON.parse(process.argv[1]); process.stdout.write(d.access_token);" "${REG_B}")
USER_B=$(node -e "const d=JSON.parse(process.argv[1]); process.stdout.write(d.user.id);" "${REG_B}")

echo "==> Verifying closed-market rejection on US-SIM..."
CLOSED_STATUS=$(curl -s -o "${TMP_DIR}/closed.json" -w "%{http_code}" -X POST "http://127.0.0.1:8080/api/v1/orders" \
  -H "Authorization: Bearer ${TOKEN_A}" \
  -H "Content-Type: application/json" \
  -H "Idempotency-Key: closed-${RUN_ID}" \
  -d '{"exchange_id":"US-SIM","symbol":"AAPL","side":"BUY","order_type":"LIMIT","time_in_force":"GTC","quantity":1,"limit_price":"228.50"}')
if [ "${CLOSED_STATUS}" != "409" ]; then
  echo "Expected 409 for closed US-SIM market, got ${CLOSED_STATUS}: $(cat "${TMP_DIR}/closed.json")" >&2
  exit 1
fi

echo "==> Verifying insufficient buying power rejection..."
INSUFF_STATUS=$(curl -s -o "${TMP_DIR}/insuff.json" -w "%{http_code}" -X POST "http://127.0.0.1:8080/api/v1/orders" \
  -H "Authorization: Bearer ${TOKEN_A}" \
  -H "Content-Type: application/json" \
  -H "Idempotency-Key: insuff-${RUN_ID}" \
  -d '{"exchange_id":"NSE-SIM","symbol":"RELIANCE","side":"BUY","order_type":"LIMIT","time_in_force":"GTC","quantity":500,"limit_price":"2945.00"}')
if [ "${INSUFF_STATUS}" != "409" ]; then
  echo "Expected 409 for insufficient funds, got ${INSUFF_STATUS}: $(cat "${TMP_DIR}/insuff.json")" >&2
  exit 1
fi

echo "==> Verifying idempotent resting BUY LIMIT, cash reservation, cross-user isolation, and cancellation..."
IDEM_REST="rest-${RUN_ID}"
REST_BODY='{"exchange_id":"NSE-SIM","symbol":"ITC","side":"BUY","order_type":"LIMIT","time_in_force":"GTC","quantity":5,"limit_price":"300.00"}'
REST_RESP=$(curl -fsS -X POST "http://127.0.0.1:8080/api/v1/orders" \
  -H "Authorization: Bearer ${TOKEN_A}" \
  -H "Content-Type: application/json" \
  -H "Idempotency-Key: ${IDEM_REST}" \
  -d "${REST_BODY}")
REST_ORD_ID=$(node -e "const d=JSON.parse(process.argv[1]); if(!d.order_id) throw new Error('missing order_id'); process.stdout.write(d.order_id);" "${REST_RESP}")

REPLAY_RESP=$(curl -fsS -X POST "http://127.0.0.1:8080/api/v1/orders" \
  -H "Authorization: Bearer ${TOKEN_A}" \
  -H "Content-Type: application/json" \
  -H "Idempotency-Key: ${IDEM_REST}" \
  -d "${REST_BODY}")
node -e 'if(JSON.parse(process.argv[1]).order_id !== process.argv[2]) throw new Error("idempotency replay returned different order_id");' "${REPLAY_RESP}" "${REST_ORD_ID}"

CONFLICT_STATUS=$(curl -s -o /dev/null -w "%{http_code}" -X POST "http://127.0.0.1:8080/api/v1/orders" \
  -H "Authorization: Bearer ${TOKEN_A}" \
  -H "Content-Type: application/json" \
  -H "Idempotency-Key: ${IDEM_REST}" \
  -d '{"exchange_id":"NSE-SIM","symbol":"ITC","side":"BUY","order_type":"LIMIT","time_in_force":"GTC","quantity":6,"limit_price":"300.00"}')
if [ "${CONFLICT_STATUS}" != "409" ]; then
  echo "Expected 409 for conflicting idempotency payload, got ${CONFLICT_STATUS}" >&2
  exit 1
fi

# Verify reserved cash = 1500.00 INR
BAL_REST=$(curl -fsS -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/account/balance?currency=INR")
node -e '
const b = JSON.parse(process.argv[1]);
const inr = b.accounts[0];
if (inr.available !== "98500.00" || inr.reserved !== "1500.00") {
  throw new Error("expected available=98500.00 reserved=1500.00, got " + JSON.stringify(inr));
}' "${BAL_REST}"

# Verify cross-user order access rejected (403/404)
OTHER_GET=$(curl -s -o /dev/null -w "%{http_code}" -H "Authorization: Bearer ${TOKEN_B}" "http://127.0.0.1:8080/api/v1/orders/${REST_ORD_ID}")
if [ "${OTHER_GET}" != "403" ] && [ "${OTHER_GET}" != "404" ]; then
  echo "Expected 403/404 when User B reads User A order, got ${OTHER_GET}" >&2
  exit 1
fi

# Cancel resting order and verify cash reservation released back to 100000.00
CANCEL_RESP=$(curl -fsS -X DELETE -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/orders/${REST_ORD_ID}")
node -e 'const d=JSON.parse(process.argv[1]); if(d.status!=="CANCELLED") throw new Error("expected CANCELLED, got "+d.status);' "${CANCEL_RESP}"

BAL_AFTER_CANCEL=$(curl -fsS -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/account/balance?currency=INR")
node -e '
const b = JSON.parse(process.argv[1]);
const inr = b.accounts[0];
if (inr.available !== "100000.00" || inr.reserved !== "0.00") {
  throw new Error("expected available=100000.00 reserved=0.00 after cancel, got " + JSON.stringify(inr));
}' "${BAL_AFTER_CANCEL}"

echo "==> Verifying /ws/v1/orders authentication, user isolation, and live synthetic BUY MARKET fill..."
cat >"${TMP_DIR}/orders_ws_check.go" <<'EOF'
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/gorilla/websocket"
)

func main() {
	tokenA := os.Getenv("TOKEN_A")
	tokenB := os.Getenv("TOKEN_B")
	idemKey := os.Getenv("IDEM_KEY")

	// Unauthenticated /ws/v1/orders must be rejected with 401.
	_, resp, err := websocket.DefaultDialer.Dial("ws://127.0.0.1:8080/ws/v1/orders", nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		panic(fmt.Sprintf("expected 401 on anonymous /ws/v1/orders, got resp=%v err=%v", resp, err))
	}

	connA, _, err := websocket.DefaultDialer.Dial("ws://127.0.0.1:8080/ws/v1/orders?token="+tokenA, nil)
	if err != nil {
		panic(err)
	}
	defer connA.Close()
	connB, _, err := websocket.DefaultDialer.Dial("ws://127.0.0.1:8080/ws/v1/orders?token="+tokenB, nil)
	if err != nil {
		panic(err)
	}
	defer connB.Close()

	_ = connA.SetReadDeadline(time.Now().Add(8 * time.Second))
	_ = connB.SetReadDeadline(time.Now().Add(1500 * time.Millisecond))

	var ack map[string]any
	if err := connA.ReadJSON(&ack); err != nil || ack["type"] != "connection.ack" {
		panic(fmt.Sprintf("bad ack A: %+v err=%v", ack, err))
	}
	if err := connB.ReadJSON(&ack); err != nil || ack["type"] != "connection.ack" {
		panic(fmt.Sprintf("bad ack B: %+v err=%v", ack, err))
	}

	payload := []byte(`{"exchange_id":"NSE-SIM","symbol":"ITC","side":"BUY","order_type":"MARKET","time_in_force":"IOC","quantity":3}`)
	req, _ := http.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/v1/orders", bytes.NewReader(payload))
	req.Header.Set("Authorization", "Bearer "+tokenA)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", idemKey)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated && res.StatusCode != http.StatusOK {
		panic(fmt.Sprintf("unexpected MARKET order status: %d", res.StatusCode))
	}
	var ord map[string]any
	if err := json.NewDecoder(res.Body).Decode(&ord); err != nil {
		panic(err)
	}
	if _, err := os.Stdout.WriteString(fmt.Sprint(ord["order_id"])); err != nil {
		panic(err)
	}

	gotOrderEv := false
	for i := 0; i < 20; i++ {
		var ev map[string]any
		if err := connA.ReadJSON(&ev); err != nil {
			break
		}
		if ev["type"] == "trading.orders.accepted" || ev["type"] == "trading.orders.updated" {
			gotOrderEv = true
			break
		}
	}
	if !gotOrderEv {
		panic("did not receive private order event for User A on /ws/v1/orders")
	}

	var leak map[string]any
	if err := connB.ReadJSON(&leak); err == nil {
		panic(fmt.Sprintf("User B leaked private order event: %+v", leak))
	}
}
EOF

MKT_ORD_ID=$(cd apps/trading-platform/api-gateway && TOKEN_A="${TOKEN_A}" TOKEN_B="${TOKEN_B}" IDEM_KEY="mkt-${RUN_ID}" go run "${TMP_DIR}/orders_ws_check.go")
echo "    -> Market order ID: ${MKT_ORD_ID}"

FILLED_OK=0
for _ in $(seq 1 20); do
  ORD_JSON=$(curl -fsS -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/orders/${MKT_ORD_ID}")
  if node -e 'const o=JSON.parse(process.argv[1]); if(o.status==="FILLED" && o.filled_quantity===3 && o.avg_fill_price_minor>0) process.exit(0); process.exit(1);' "${ORD_JSON}" 2>/dev/null; then
    FILLED_OK=1
    break
  fi
  sleep 0.25
done
if [ "${FILLED_OK}" -ne 1 ]; then
  echo "Synthetic MARKET BUY order did not reach FILLED state" >&2
  curl -fsS -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/orders/${MKT_ORD_ID}" >&2
  exit 1
fi

echo "==> Verifying User-to-User partial fill matching and remaining-reservation release..."
curl -fsS -H "X-Admin-API-Key: ${API_KEY}" -X POST "http://127.0.0.1:8084/api/v1/admin/simulation/pause" >/dev/null
TCS_BOOK=$(curl -fsS "http://127.0.0.1:8080/api/v1/matching/book/NSE-SIM/TCS?depth=5")
MID_MINOR=$(node -e '
const b = JSON.parse(process.argv[1]);
const bid = b.bids[0].price_minor;
const ask = b.asks[0].price_minor;
const mid = Math.floor((bid + ask) / 2 / 5) * 5;
if (mid <= bid || mid >= ask) {
  throw new Error("Spread too narrow for safe midpoint check: bid=" + bid + " ask=" + ask);
}
process.stdout.write(String(mid));
' "${TCS_BOOK}")
echo "    -> Selected inside-spread midpoint for NSE-SIM:TCS = ${MID_MINOR} minor units"

ACCT_B_ID=$(docker compose exec -T postgres psql -U tickr -d tickr_trading -t -A -c \
  "SELECT id FROM trading_accounts WHERE user_id='${USER_B}' AND currency='INR' LIMIT 1;")
docker compose exec -T postgres psql -U tickr -d tickr_trading -v ON_ERROR_STOP=1 -c \
  "INSERT INTO positions (account_id, user_id, instrument_id, exchange_id, symbol, currency, total_quantity, reserved_quantity, avg_cost_minor) VALUES ('${ACCT_B_ID}', '${USER_B}', 'NSE-SIM:TCS', 'NSE-SIM', 'TCS', 'INR', 10, 0, ${MID_MINOR}) ON CONFLICT (account_id, instrument_id) DO UPDATE SET total_quantity = 10, reserved_quantity = 0;" >/dev/null

SELL_B_JSON=$(curl -fsS -X POST "http://127.0.0.1:8080/api/v1/orders" \
  -H "Authorization: Bearer ${TOKEN_B}" \
  -H "Content-Type: application/json" \
  -H "Idempotency-Key: sell-b-${RUN_ID}" \
  -d "{\"exchange_id\":\"NSE-SIM\",\"symbol\":\"TCS\",\"side\":\"SELL\",\"order_type\":\"LIMIT\",\"time_in_force\":\"GTC\",\"quantity\":10,\"limit_price_minor\":${MID_MINOR}}")
SELL_B_ID=$(node -e "process.stdout.write(JSON.parse(process.argv[1]).order_id)" "${SELL_B_JSON}")

# Wait briefly for resting order to appear on matching book
REST_BOOK_OK=0
for _ in $(seq 1 20); do
  B_NOW=$(curl -fsS "http://127.0.0.1:8080/api/v1/matching/book/NSE-SIM/TCS?depth=10")
  if node -e 'const b=JSON.parse(process.argv[1]), p=Number(process.argv[2]); if((b.asks||[]).some(a=>a.price_minor===p && a.user_quantity>=10)) process.exit(0); process.exit(1);' "${B_NOW}" "${MID_MINOR}" 2>/dev/null; then
    REST_BOOK_OK=1
    break
  fi
  sleep 0.25
done
if [ "${REST_BOOK_OK}" -ne 1 ]; then
  echo "User B resting SELL order did not appear on matching book" >&2
  exit 1
fi

BUY_A_JSON=$(curl -fsS -X POST "http://127.0.0.1:8080/api/v1/orders" \
  -H "Authorization: Bearer ${TOKEN_A}" \
  -H "Content-Type: application/json" \
  -H "Idempotency-Key: buy-a-${RUN_ID}" \
  -d "{\"exchange_id\":\"NSE-SIM\",\"symbol\":\"TCS\",\"side\":\"BUY\",\"order_type\":\"LIMIT\",\"time_in_force\":\"GTC\",\"quantity\":4,\"limit_price_minor\":${MID_MINOR}}")
BUY_A_ID=$(node -e "process.stdout.write(JSON.parse(process.argv[1]).order_id)" "${BUY_A_JSON}")

U2U_OK=0
for _ in $(seq 1 20); do
  O_A=$(curl -fsS -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/orders/${BUY_A_ID}")
  O_B=$(curl -fsS -H "Authorization: Bearer ${TOKEN_B}" "http://127.0.0.1:8080/api/v1/orders/${SELL_B_ID}")
  if node -e '
    const a=JSON.parse(process.argv[1]), b=JSON.parse(process.argv[2]);
    if (a.status==="FILLED" && a.filled_quantity===4 && b.status==="PARTIALLY_FILLED" && b.filled_quantity===4 && b.remaining_quantity===6) process.exit(0);
    process.exit(1);
  ' "${O_A}" "${O_B}" 2>/dev/null; then
    U2U_OK=1
    break
  fi
  sleep 0.25
done
if [ "${U2U_OK}" -ne 1 ]; then
  echo "User-to-user partial fill check failed" >&2
  curl -fsS -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/orders/${BUY_A_ID}" >&2
  curl -fsS -H "Authorization: Bearer ${TOKEN_B}" "http://127.0.0.1:8080/api/v1/orders/${SELL_B_ID}" >&2
  exit 1
fi

# Cancel User B remaining 6 shares cleanly
CANCEL_B=$(curl -fsS -X DELETE -H "Authorization: Bearer ${TOKEN_B}" "http://127.0.0.1:8080/api/v1/orders/${SELL_B_ID}")
node -e 'const d=JSON.parse(process.argv[1]); if(d.status!=="CANCELLED") throw new Error("expected CANCELLED for remainder, got "+d.status);' "${CANCEL_B}"

echo "==> Verifying GET /api/v1/orders user list endpoint..."
LIST_A=$(curl -fsS -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/orders?limit=10")
node -e '
const res = JSON.parse(process.argv[1]);
const ids = new Set((res.orders || []).map(o => o.order_id));
if (!ids.has(process.argv[2]) || !ids.has(process.argv[3]) || ids.has(process.argv[4])) {
  throw new Error("unexpected order list contents: " + JSON.stringify(res));
}' "${LIST_A}" "${REST_ORD_ID}" "${BUY_A_ID}" "${SELL_B_ID}"

echo "==> Verifying durable DB records (trades, order_events, matching_commands)..."
SYN_COUNT=$(docker compose exec -T postgres psql -U tickr -d tickr_trading -t -A -c \
  "SELECT COUNT(*) FROM trades WHERE buy_order_id='${MKT_ORD_ID}' AND counterparty_type='SYNTHETIC';")
U2U_COUNT=$(docker compose exec -T postgres psql -U tickr -d tickr_trading -t -A -c \
  "SELECT COUNT(*) FROM trades WHERE buy_order_id='${BUY_A_ID}' AND sell_order_id='${SELL_B_ID}' AND counterparty_type='USER_TO_USER';")
EV_COUNT=$(docker compose exec -T postgres psql -U tickr -d tickr_trading -t -A -c \
  "SELECT COUNT(*) FROM order_events WHERE order_id IN ('${REST_ORD_ID}','${MKT_ORD_ID}','${BUY_A_ID}','${SELL_B_ID}');")

if [ "${SYN_COUNT}" -lt 1 ] || [ "${U2U_COUNT}" -lt 1 ] || [ "${EV_COUNT}" -lt 8 ]; then
  echo "Unexpected DB counts: syn=${SYN_COUNT}, u2u=${U2U_COUNT}, events=${EV_COUNT}" >&2
  exit 1
fi
echo "    -> Verified SYNTHETIC trades=${SYN_COUNT}, USER_TO_USER trades=${U2U_COUNT}, order_events=${EV_COUNT}"

echo "==> Resetting simulation state cleanly..."
curl -fsS -H "X-Admin-API-Key: ${API_KEY}" -X POST "http://127.0.0.1:8084/api/v1/admin/simulation/reset" -d '{}' | grep -q '"STOPPED"'

echo "PHASE 5 + PHASE 6 END-TO-END VERIFICATION PASSED"

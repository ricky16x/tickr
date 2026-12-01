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

echo "==> Building all 11 Phase 2-7 Go services..."
(cd apps/market-simulation/instrument-service && go build -o "${TMP_DIR}/instrument-service" ./cmd/server)
(cd apps/market-simulation/market-engine && go build -o "${TMP_DIR}/market-engine" ./cmd/server)
(cd apps/market-simulation/market-data-api && go build -o "${TMP_DIR}/market-data-api" ./cmd/server)
(cd apps/market-simulation/market-admin-service && go build -o "${TMP_DIR}/market-admin-service" ./cmd/server)
(cd apps/trading-platform/ledger-service && go build -o "${TMP_DIR}/ledger-service" ./cmd/server)
(cd apps/trading-platform/user-service && go build -o "${TMP_DIR}/user-service" ./cmd/server)
(cd apps/trading-platform/matching-engine && go build -o "${TMP_DIR}/matching-engine" ./cmd/server)
(cd apps/trading-platform/order-service && go build -o "${TMP_DIR}/order-service" ./cmd/server)
(cd apps/trading-platform/portfolio-service && go build -o "${TMP_DIR}/portfolio-service" ./cmd/server)
(cd apps/trading-platform/notification-service && go build -o "${TMP_DIR}/notification-service" ./cmd/server)
(cd apps/trading-platform/api-gateway && go build -o "${TMP_DIR}/api-gateway" ./cmd/server)

echo "==> Starting all 11 services..."
"${TMP_DIR}/instrument-service" >"${TMP_DIR}/instrument.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/market-engine" >"${TMP_DIR}/engine.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/market-data-api" >"${TMP_DIR}/data-api.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/market-admin-service" >"${TMP_DIR}/admin.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/ledger-service" >"${TMP_DIR}/ledger.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/user-service" >"${TMP_DIR}/user.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/matching-engine" >"${TMP_DIR}/matching.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/order-service" >"${TMP_DIR}/order.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/portfolio-service" >"${TMP_DIR}/portfolio.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/notification-service" >"${TMP_DIR}/notification.log" 2>&1 & PIDS+=($!)
"${TMP_DIR}/api-gateway" >"${TMP_DIR}/gateway.log" 2>&1 & PIDS+=($!)

for port in 8081 8082 8083 8084 8086 8085 8088 8087 8089 8090 8080; do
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
echo "==> All 11 services passed /readyz"

API_KEY="${ADMIN_API_KEY:-tickr_local_admin_key}"
echo "==> Starting market simulation and waiting for synthetic orderbook..."
curl -fsS -H "X-Admin-API-Key: ${API_KEY}" -X POST "http://127.0.0.1:8084/api/v1/admin/simulation/start" | grep -q '"RUNNING"'
BOOK_OK=0
for _ in $(seq 1 24); do
  BOOK_JSON=$(curl -fsS "http://127.0.0.1:8080/api/v1/matching/book/NSE-SIM/TCS?depth=5" || true)
  if node -e 'const b=JSON.parse(process.argv[1]); if ((b.bids||[]).length>0 && (b.asks||[]).length>0) process.exit(0); process.exit(1);' "${BOOK_JSON}" 2>/dev/null; then
    BOOK_OK=1
    break
  fi
  sleep 0.5
done
[ "${BOOK_OK}" -eq 1 ]

RUN_ID="$(date +%s%N)"
EMAIL_A="p7-a-${RUN_ID}@tickr.dev"
EMAIL_B="p7-b-${RUN_ID}@tickr.dev"

REG_A=$(curl -fsS -X POST "http://127.0.0.1:8080/api/v1/auth/register" \
  -H "Content-Type: application/json" \
  -d "{\"email\":\"${EMAIL_A}\",\"display_name\":\"Phase7 Buyer\",\"password\":\"StrongPass!2026\"}")
REG_B=$(curl -fsS -X POST "http://127.0.0.1:8080/api/v1/auth/register" \
  -H "Content-Type: application/json" \
  -d "{\"email\":\"${EMAIL_B}\",\"display_name\":\"Phase7 Counterparty\",\"password\":\"StrongPass!2026\"}")

TOKEN_A=$(node -e "process.stdout.write(JSON.parse(process.argv[1]).access_token);" "${REG_A}")
USER_A=$(node -e "process.stdout.write(JSON.parse(process.argv[1]).user.id);" "${REG_A}")
TOKEN_B=$(node -e "process.stdout.write(JSON.parse(process.argv[1]).access_token);" "${REG_B}")

echo "==> Verifying unauthenticated /api/v1/portfolio/summary and /ws/v1/portfolio reject 401..."
[ "$(curl -s -o /dev/null -w "%{http_code}" "http://127.0.0.1:8080/api/v1/portfolio/summary")" = "401" ]
[ "$(curl -s -o /dev/null -w "%{http_code}" "http://127.0.0.1:8080/api/v1/notifications")" = "401" ]

echo "==> Verifying /ws/v1/portfolio authentication, isolation, and real-time position update..."
cat >"${TMP_DIR}/ws_portfolio_check.go" <<'EOF'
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
	idem := os.Getenv("IDEM_BUY")

	_, resp, err := websocket.DefaultDialer.Dial("ws://127.0.0.1:8080/ws/v1/portfolio", nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		panic(fmt.Sprintf("expected 401 on anonymous /ws/v1/portfolio, got resp=%v err=%v", resp, err))
	}

	connA, _, err := websocket.DefaultDialer.Dial("ws://127.0.0.1:8080/ws/v1/portfolio?token="+tokenA, nil)
	if err != nil {
		panic(err)
	}
	defer connA.Close()
	connB, _, err := websocket.DefaultDialer.Dial("ws://127.0.0.1:8080/ws/v1/portfolio?token="+tokenB, nil)
	if err != nil {
		panic(err)
	}
	defer connB.Close()

	_ = connA.SetReadDeadline(time.Now().Add(12 * time.Second))
	_ = connB.SetReadDeadline(time.Now().Add(1500 * time.Millisecond))

	var ack map[string]any
	if err := connA.ReadJSON(&ack); err != nil || ack["type"] != "connection.ack" {
		panic(fmt.Sprintf("bad ack A: %+v err=%v", ack, err))
	}
	if err := connB.ReadJSON(&ack); err != nil || ack["type"] != "connection.ack" {
		panic(fmt.Sprintf("bad ack B: %+v err=%v", ack, err))
	}

	req, _ := http.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/v1/orders",
		bytes.NewReader([]byte(`{"exchange_id":"NSE-SIM","symbol":"TCS","side":"BUY","order_type":"MARKET","time_in_force":"IOC","quantity":3}`)))
	req.Header.Set("Authorization", "Bearer "+tokenA)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", idem)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated && res.StatusCode != http.StatusOK {
		panic(fmt.Sprintf("unexpected MARKET BUY status: %d", res.StatusCode))
	}
	var ord map[string]any
	_ = json.NewDecoder(res.Body).Decode(&ord)
	_, _ = os.Stdout.WriteString(fmt.Sprint(ord["order_id"]))

	gotPosEv := false
	for i := 0; i < 30; i++ {
		var ev map[string]any
		if err := connA.ReadJSON(&ev); err != nil {
			break
		}
		if ev["type"] == "trading.positions.updated" || ev["type"] == "trading.account.updated" {
			gotPosEv = true
			break
		}
	}
	if !gotPosEv {
		panic("did not receive private trading.positions.updated / trading.account.updated over /ws/v1/portfolio")
	}

	var leak map[string]any
	if err := connB.ReadJSON(&leak); err == nil {
		panic(fmt.Sprintf("User B received User A private portfolio event: %+v", leak))
	}
}
EOF

BUY_ORD_ID=$(cd apps/trading-platform/api-gateway && TOKEN_A="${TOKEN_A}" TOKEN_B="${TOKEN_B}" IDEM_BUY="p7-buy-${RUN_ID}" go run "${TMP_DIR}/ws_portfolio_check.go")
echo "    -> Settled BUY order ID: ${BUY_ORD_ID}"

echo "==> Verifying settled position (3 TCS), ledger cash release, and trade view for User A..."
SETTLED_OK=0
for _ in $(seq 1 25); do
  POS_JSON=$(curl -fsS -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/portfolio/positions?currency=INR")
  BAL_JSON=$(curl -fsS -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/account/balance?currency=INR")
  if node -e '
    const p = JSON.parse(process.argv[1]);
    const b = JSON.parse(process.argv[2]);
    const tcs = (p.positions||[]).find(x => x.symbol === "TCS");
    const inr = (b.accounts||[])[0];
    if (tcs && tcs.total_quantity === 3 && tcs.available_quantity === 3 && inr && inr.reserved === "0.00") process.exit(0);
    process.exit(1);
  ' "${POS_JSON}" "${BAL_JSON}" 2>/dev/null; then
    SETTLED_OK=1
    break
  fi
  sleep 0.3
done
if [ "${SETTLED_OK}" -ne 1 ]; then
  echo "BUY settlement failed to update position + release slippage reserve cleanly" >&2
  curl -fsS -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/portfolio/positions" >&2
  curl -fsS -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/account/balance" >&2
  exit 1
fi

echo "==> Executing User-to-User partial SELL (User A sells 3 TCS, User B buys 2, User A cancels 1)..."
curl -fsS -H "X-Admin-API-Key: ${API_KEY}" -X POST "http://127.0.0.1:8084/api/v1/admin/simulation/pause" >/dev/null
TCS_BOOK=$(curl -fsS "http://127.0.0.1:8080/api/v1/matching/book/NSE-SIM/TCS?depth=5")
MID_MINOR=$(node -e '
const b = JSON.parse(process.argv[1]);
const bid = b.bids[0].price_minor;
const ask = b.asks[0].price_minor;
const mid = Math.floor((bid + ask) / 2 / 5) * 5;
if (mid <= bid || mid >= ask) throw new Error("spread too tight");
process.stdout.write(String(mid));
' "${TCS_BOOK}")

SELL_A=$(curl -fsS -X POST "http://127.0.0.1:8080/api/v1/orders" \
  -H "Authorization: Bearer ${TOKEN_A}" \
  -H "Content-Type: application/json" \
  -H "Idempotency-Key: p7-sell-a-${RUN_ID}" \
  -d "{\"exchange_id\":\"NSE-SIM\",\"symbol\":\"TCS\",\"side\":\"SELL\",\"order_type\":\"LIMIT\",\"time_in_force\":\"GTC\",\"quantity\":3,\"limit_price_minor\":${MID_MINOR}}")
SELL_A_ID=$(node -e "process.stdout.write(JSON.parse(process.argv[1]).order_id)" "${SELL_A}")

for _ in $(seq 1 20); do
  B_NOW=$(curl -fsS "http://127.0.0.1:8080/api/v1/matching/book/NSE-SIM/TCS?depth=10")
  if node -e 'const b=JSON.parse(process.argv[1]), p=Number(process.argv[2]); if((b.asks||[]).some(a=>a.price_minor===p && a.user_quantity>=3)) process.exit(0); process.exit(1);' "${B_NOW}" "${MID_MINOR}" 2>/dev/null; then
    break
  fi
  sleep 0.25
done

curl -fsS -X POST "http://127.0.0.1:8080/api/v1/orders" \
  -H "Authorization: Bearer ${TOKEN_B}" \
  -H "Content-Type: application/json" \
  -H "Idempotency-Key: p7-buy-b-${RUN_ID}" \
  -d "{\"exchange_id\":\"NSE-SIM\",\"symbol\":\"TCS\",\"side\":\"BUY\",\"order_type\":\"LIMIT\",\"time_in_force\":\"GTC\",\"quantity\":2,\"limit_price_minor\":${MID_MINOR}}" >/dev/null

# Wait until User A SELL fills 2 and settles, then cancel remaining 1 share
U2U_SETTLED=0
for _ in $(seq 1 30); do
  TR_A=$(curl -fsS -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/portfolio/trades?instrument_id=NSE-SIM:TCS")
  TR_B=$(curl -fsS -H "Authorization: Bearer ${TOKEN_B}" "http://127.0.0.1:8080/api/v1/portfolio/trades?instrument_id=NSE-SIM:TCS")
  if node -e '
    const a=JSON.parse(process.argv[1]).trades||[], b=JSON.parse(process.argv[2]).trades||[];
    const sa = a.find(x=>x.side==="SELL" && x.settlement_status==="SETTLED" && x.quantity===2);
    const sb = b.find(x=>x.side==="BUY" && x.settlement_status==="SETTLED" && x.quantity===2);
    if (sa && sb) process.exit(0);
    process.exit(1);
  ' "${TR_A}" "${TR_B}" 2>/dev/null; then
    U2U_SETTLED=1
    break
  fi
  sleep 0.3
done
[ "${U2U_SETTLED}" -eq 1 ]

curl -fsS -X DELETE -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/orders/${SELL_A_ID}" | grep -q '"CANCELLED"'

# User A should end with 1 available TCS, 0 reserved TCS, User B with 2 TCS
FINAL_POS_A=$(curl -fsS -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/portfolio/positions?currency=INR")
FINAL_POS_B=$(curl -fsS -H "Authorization: Bearer ${TOKEN_B}" "http://127.0.0.1:8080/api/v1/portfolio/positions?currency=INR")
node -e '
const a = (JSON.parse(process.argv[1]).positions||[]).find(x=>x.symbol==="TCS");
const b = (JSON.parse(process.argv[2]).positions||[]).find(x=>x.symbol==="TCS");
if (!a || a.total_quantity!==1 || a.reserved_quantity!==0 || a.available_quantity!==1) {
  throw new Error("unexpected User A final position: "+JSON.stringify(a));
}
if (!b || b.total_quantity!==2 || b.reserved_quantity!==0 || b.available_quantity!==2) {
  throw new Error("unexpected User B final position: "+JSON.stringify(b));
}
' "${FINAL_POS_A}" "${FINAL_POS_B}"

echo "==> Verifying snapshots, portfolio performance, notifications, and full reconciliation..."
curl -fsS -X POST -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/portfolio/snapshots" >/dev/null
PERF_A=$(curl -fsS -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/portfolio/performance?currency=INR")
node -e 'if ((JSON.parse(process.argv[1]).snapshots||[]).length < 1) throw new Error("expected >= 1 portfolio snapshot");' "${PERF_A}"

REC_A=$(curl -fsS -X POST -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/portfolio/reconcile")
node -e 'const r=JSON.parse(process.argv[1]); if(r.status!=="CLEAN" && r.status!=="REPAIRED") throw new Error("reconcile failed: "+JSON.stringify(r)); if(r.discrepancy_count!==0) throw new Error("unexpected discrepancies: "+JSON.stringify(r));' "${REC_A}"

NOTIF_OK=0
for _ in $(seq 1 20); do
  NOTIF_A=$(curl -fsS -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/notifications")
  if node -e 'const n=JSON.parse(process.argv[1]).notifications||[]; if(n.some(x=>x.delivery_status==="SENT")) process.exit(0); process.exit(1);' "${NOTIF_A}" 2>/dev/null; then
    NOTIF_OK=1
    break
  fi
  sleep 0.3
done
if [ "${NOTIF_OK}" -ne 1 ]; then
  echo "Expected SENT notification in notification-service via Kafka->RabbitMQ pipeline" >&2
  curl -fsS -H "Authorization: Bearer ${TOKEN_A}" "http://127.0.0.1:8080/api/v1/notifications" >&2
  exit 1
fi

echo "==> Resetting simulation state cleanly..."
curl -fsS -H "X-Admin-API-Key: ${API_KEY}" -X POST "http://127.0.0.1:8084/api/v1/admin/simulation/reset" -d '{}' | grep -q '"STOPPED"'

echo "PHASE 7 END-TO-END WORKFLOW VERIFICATION PASSED (user=${USER_A})"

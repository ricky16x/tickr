#!/usr/bin/env node
// TICKR black-box load + integrity test. Dependency-free (Node >= 18). Talks only to the api-gateway.
//
//   node tests/load/loadtest.mjs --base http://127.0.0.1:8080 --users 20 --orders 50 --concurrency 32
//
// What it asserts (exit code 1 when any fails):
//   1. no 5xx/network errors (unless --tolerate-errors, used by chaos runs)
//   2. idempotent replay: re-sending an Idempotency-Key returns the SAME order id (no duplicate order)
//   3. every trade settles: no PENDING/FAILED settlements remain after --settle-wait seconds
//   4. zero reconciliation drift: POST /portfolio/reconcile reports 0 discrepancies for every user
//   5. ledger balance invariant: available + reserved == total (exact decimal arithmetic)
// It prints measured latency percentiles/throughput; nothing is estimated or extrapolated.
import { mkdirSync, writeFileSync } from "node:fs";
import { offsetPrice, parseArgs, pool, summarize } from "./lib.mjs";

const opt = parseArgs(process.argv.slice(2), {
  base: "http://127.0.0.1:8080", users: 10, orders: 30, concurrency: 16, symbol: "", exchange: "",
  "replay-sample": 20, "settle-wait": 60, out: "tests/load/results", "tolerate-errors": false, "recovery-wait": 60,
});

const runId = Date.now().toString(36);
const log = (...a) => console.error(`[${new Date().toISOString().slice(11, 19)}]`, ...a);
const failures = [];
const check = (ok, msg) => { if (!ok) { failures.push(msg); log("FAIL:", msg); } };

async function call(path, { method = "GET", body, token, headers = {} } = {}) {
  const t0 = performance.now();
  try {
    const res = await fetch(opt.base + path, {
      method,
      headers: { "Content-Type": "application/json", ...(token ? { Authorization: `Bearer ${token}` } : {}), ...headers },
      body: body ? JSON.stringify(body) : undefined,
    });
    const text = await res.text();
    let json = null;
    try { json = text ? JSON.parse(text) : null; } catch { /* non-JSON body */ }
    return { status: res.status, json, ms: performance.now() - t0 };
  } catch (e) {
    return { status: 0, json: null, ms: performance.now() - t0, error: String(e.cause?.code ?? e.message) };
  }
}

const dec = (s) => { const [w, f = ""] = String(s).split("."); return BigInt(w + f.padEnd(2, "0").slice(0, 2)); };

// ---------------------------------------------------------------- pre-flight
const inst = await call("/api/v1/market/instruments?status=ACTIVE");
if (inst.status !== 200) { log("gateway/market-data not reachable:", inst.status, inst.error ?? ""); process.exit(2); }
const instruments = inst.json.instruments;
const target = instruments.find((i) => (!opt.symbol || i.symbol === opt.symbol) && (!opt.exchange || i.exchange_id === opt.exchange)) ?? instruments[0];
const q = await call(`/api/v1/market/quotes/${target.symbol}`);
if (q.status !== 200) { log("no quote for", target.symbol); process.exit(2); }
const refPrice = (q.json.quote.last_price_minor / 100).toFixed(2);
log(`target ${target.exchange_id}:${target.symbol} ref=${refPrice} users=${opt.users} orders/user=${opt.orders} concurrency=${opt.concurrency}`);

// ---------------------------------------------------------------- users
const users = [];
await pool(Array.from({ length: opt.users }, (_, i) => async () => {
  const email = `load+${runId}-${i}@tickr.test`;
  const r = await call("/api/v1/auth/register", { method: "POST", body: { email, display_name: `Load ${i}`, password: `Lt-${runId}-pass-${i}!` } });
  if (r.status === 201 || r.status === 200) users.push({ email, token: r.json.access_token, id: r.json.user.id, orders: [] });
  else log("register failed", r.status, r.json?.error?.message ?? r.error);
}), 4);
check(users.length === opt.users, `registered ${users.length}/${opt.users} users`);
if (!users.length) { process.exit(2); }

// ---------------------------------------------------------------- order submission
const lat = [];
const statuses = new Map();
let serverErrors = 0, accepted = 0, rejected = 0;
const tasks = [];
for (const u of users) {
  for (let n = 0; n < opt.orders; n++) {
    tasks.push(async () => {
      const side = n % 2 === 0 ? "BUY" : "SELL";
      const body = {
        exchange_id: target.exchange_id, symbol: target.symbol, side, order_type: "LIMIT", time_in_force: "DAY",
        quantity: 1 + (n % 5), limit_price: offsetPrice(refPrice, side === "BUY" ? -(n % 4) : n % 4),
      };
      const key = `load-${runId}-${u.id}-${n}`;
      const r = await call("/api/v1/orders", { method: "POST", token: u.token, body, headers: { "Idempotency-Key": key } });
      lat.push(r.ms);
      statuses.set(r.status, (statuses.get(r.status) ?? 0) + 1);
      if (r.status === 0 || r.status >= 500) serverErrors++;
      else if (r.status === 200 || r.status === 201 || r.status === 202) { accepted++; u.orders.push({ key, body, id: r.json?.order_id }); }
      else rejected++;
    });
  }
}
const t0 = performance.now();
await pool(tasks, opt.concurrency);
const elapsedS = (performance.now() - t0) / 1000;
log(`submitted ${tasks.length} orders in ${elapsedS.toFixed(2)}s: accepted=${accepted} rejected=${rejected} errors=${serverErrors}`);
if (!opt["tolerate-errors"]) {
  check(serverErrors === 0, `${serverErrors} requests failed with 5xx/network errors`);
  check(accepted > 0, "no orders were accepted (ensure market simulation is running in an OPEN session)");
}

// ---------------------------------------------------------------- idempotent replay
let replayMismatch = 0, replayChecked = 0;
const sample = users.flatMap((u) => u.orders.map((o) => ({ u, o }))).slice(0, opt["replay-sample"]);
await pool(sample.map(({ u, o }) => async () => {
  const r = await call("/api/v1/orders", { method: "POST", token: u.token, body: o.body, headers: { "Idempotency-Key": o.key } });
  replayChecked++;
  if (!(r.status === 200 || r.status === 201) || r.json?.order_id !== o.id) { replayMismatch++; log("replay mismatch", o.key, r.status, r.json?.order_id, "!=", o.id); }
}), opt.concurrency);
check(replayMismatch === 0, `${replayMismatch}/${replayChecked} idempotent replays did not return the original order`);

// ---------------------------------------------------------------- settlement drain
async function settlementBacklog() {
  let pending = 0, failed = 0;
  for (const u of users) {
    const r = await call("/api/v1/portfolio/trades?limit=500", { token: u.token });
    for (const t of r.json?.trades ?? []) {
      if (t.settlement_status === "PENDING") pending++;
      else if (t.settlement_status === "FAILED") failed++;
    }
  }
  return { pending, failed };
}
let backlog = await settlementBacklog();
const deadline = Date.now() + opt["settle-wait"] * 1000;
while (backlog.pending > 0 && Date.now() < deadline) {
  await new Promise((r) => setTimeout(r, 2000));
  backlog = await settlementBacklog();
}
check(backlog.pending === 0, `${backlog.pending} trade settlements still PENDING after ${opt["settle-wait"]}s`);
check(backlog.failed === 0, `${backlog.failed} trade settlements FAILED`);

// ---------------------------------------------------------------- reconciliation + ledger invariant
let discrepancies = 0, repaired = 0, reconcileErrors = 0, invariantBreaks = 0;
for (const u of users) {
  const r = await call("/api/v1/portfolio/reconcile", { method: "POST", token: u.token, body: {} });
  if (r.status !== 200) { reconcileErrors++; continue; }
  discrepancies += r.json.discrepancy_count; repaired += r.json.repaired_count;
  const b = await call("/api/v1/account/balance", { token: u.token });
  for (const a of b.json?.accounts ?? []) {
    if (dec(a.available) + dec(a.reserved) !== dec(a.total)) { invariantBreaks++; log("ledger invariant broken", u.id, a); }
  }
}
check(reconcileErrors === 0, `${reconcileErrors} reconcile calls failed`);
check(discrepancies === 0, `reconciliation found ${discrepancies} discrepancies (${repaired} repaired)`);
check(invariantBreaks === 0, `${invariantBreaks} accounts violate available + reserved == total`);

// ---------------------------------------------------------------- report
const report = {
  run_id: runId, base: opt.base, target: `${target.exchange_id}:${target.symbol}`, reference_price: refPrice,
  users: users.length, orders_sent: tasks.length, accepted, rejected, server_errors: serverErrors,
  http_status_counts: Object.fromEntries(statuses), duration_s: +elapsedS.toFixed(3),
  throughput_orders_per_s: +(tasks.length / elapsedS).toFixed(1),
  submit_latency_ms: Object.fromEntries(Object.entries(summarize(lat)).map(([k, v]) => [k, typeof v === "number" ? +v.toFixed(2) : v])),
  idempotent_replays: { checked: replayChecked, mismatches: replayMismatch },
  settlement_backlog: backlog, reconciliation: { discrepancies, repaired, errors: reconcileErrors }, ledger_invariant_breaks: invariantBreaks,
  failures, passed: failures.length === 0,
};
mkdirSync(opt.out, { recursive: true });
const file = `${opt.out}/load-${runId}.json`;
writeFileSync(file, JSON.stringify(report, null, 2));
console.log(JSON.stringify(report, null, 2));
log(`report written to ${file}`);
process.exit(report.passed ? 0 : 1);

# Frontend (Phase 9) — Trading Dashboard

`frontend/trading-dashboard/` — Next.js 15 (App Router), React 19, **JavaScript only**, Tailwind CSS 4, `lightweight-charts` 5 (canvas).
It talks to exactly two backends: the **api-gateway** (REST + WebSocket) and, from `/admin` only, **market-admin-service**.
It never touches PostgreSQL, MongoDB, Redis, Kafka or RabbitMQ.

## Run it

```bash
npm install                 # repo root (workspace)
npm run dev:web             # http://localhost:3000  (gateway on :8080, admin service on :8084)
npm run build:web           # production build (lint + compile)
npm run lint:web
npm run test:web            # Vitest: money, prom parser, WS batching, API client, DataTable, order ticket
```

Environment (all optional; defaults target a local stack):

| Variable | Default | Purpose |
|----------|---------|---------|
| `TICKR_GATEWAY_URL` | `http://127.0.0.1:8080` | build/start-time target of the `/gw/*` rewrite |
| `TICKR_ADMIN_URL` | `http://127.0.0.1:8084` | target of the `/admin-api/*` rewrite (admin page only) |
| `NEXT_PUBLIC_WS_URL` | `ws(s)://<page host>:8080` | WebSocket base; inlined at build time |
| `TICKR_OBS_HOST` / `TICKR_OBS_HOSTS` | `127.0.0.1` / – | where the Observatory route probes `/readyz` and `/metrics` (`8080=api-gateway,…` in containers) |
| `NEXT_OUTPUT=standalone` | – | emit the minimal server used by `deployments/docker/Dockerfile.web` |

The gateway has no CORS layer, so the browser only calls same-origin paths; Next proxies `/gw/*` → gateway and `/admin-api/*` →
admin service. WebSockets connect directly to the gateway (browsers do not apply CORS to them) with `?token=<JWT>` for private feeds.

## Pages

| Route | What it shows | Backend |
|-------|---------------|---------|
| `/overview` | accounts (net equity, cash available/reserved, P&L), equity curve + cumulative return, sessions, top movers, notifications, live risk alerts | `portfolio/summary`, `portfolio/performance`, `market/sessions`, `notifications`, WS |
| `/markets` | instrument explorer (NSE-SIM / US-SIM), sector filter, live quotes | `market/instruments`, `market/quotes/{s}`, WS `quotes` |
| `/trading` | candlestick + volume (1m–1d), crosshair OHLCV HUD, SMA/EMA/Bollinger overlays, RSI/MACD sub-panes, live last candle, depth ladder (click → price), tick tape, order ticket, open orders/history, positions | `market/candles`, `analytics/indicators`, `matching/book`, `orders`, WS `candles`/`orderbook`/`quotes` + private feeds |
| `/portfolio` | balances, equity curve + cumulative return, holdings, settled trades, *Capture snapshot*, *Reconcile* | `portfolio/*` |
| `/orders` | full blotter, status filter, event timeline, cancel | `orders`, `orders/{id}`, `DELETE orders/{id}` |
| `/watchlists` | multiple named lists (stored in the browser) with live prices | WS `quotes` |
| `/strategy-lab` | strategy save/load, backtest, equity + underwater drawdown (one synchronised chart), trades, comparison bars + Sharpe ranking, regime & risk diagnostics, scenarios, reports | `analytics/*` |
| `/admin` | status/clock, start/stop/pause/resume, speed, scenario, shock, instrument halt/activate, reset (confirmed) | market-admin-service |
| `/observatory` | `/readyz` + `/metrics` for all 12 services (req/s, latency, Kafka publish/s, goroutines, RSS, sparklines), WS stream health, risk alerts, notification audit | `/api/obs/[port]/[kind]` (server-side probe), notifications |
| `/login` | sign in / register with client-side validation | `auth/*` |

Keyboard: `/` symbol search, `B` / `S` side, `Q` quantity (trading), `Enter`/arrows in dialogs, `Esc` dismiss.

## Design system (`src/app/globals.css`, `src/components/ui.js`)

Matte obsidian tokens (`canvas #090B0E`, `surface #10141B`, hairline `#1E2631`), restrained up/down green/red, mono + `tabular-nums`
right-aligned numerics, 24 px fixed rows, 1 px borders, no gradients/glows/blur/shadows, controls change within 50 ms, flash animation
only on live price cells (`steps()`; disabled under `prefers-reduced-motion`). Building blocks: `Pane`, `DataTable` (sortable, keyboard-operable),
`PriceCell`, `Pnl`, `Seg`, `Async` (loading / error+retry / empty / content), `Toast`.

## Data flow and performance design

* **WebSocket batching** (`src/lib/ws.js`): `ManagedSocket` queues frames and flushes once per `requestAnimationFrame`; reconnect uses exponential
  backoff (250 ms → 8 s) and re-sends active subscriptions. Unit-tested: 500 frames → one batch.
* **Fine-grained subscriptions**: quotes, books, candles and tape live in keyed external stores consumed through `useSyncExternalStore`
  (`useQuote(symbol)` etc.), so a tick re-renders only the cell/row showing that symbol — not forms or tables.
* **Canvas rendering**: all charts are `lightweight-charts` canvases or DPR-aware custom canvases (sparklines, comparison bars).
* **Cancellation**: `useFetch` aborts the in-flight request when inputs change, so rapid symbol switches never race.
* **Private events are invalidation signals**: `/ws/v1/orders` and `/ws/v1/portfolio` events trigger a throttled (250 ms) refetch; REST stays
  the source of truth, so the UI cannot drift from the ledger. Each socket consumes only its own event family (the gateway fans every user
  event out to every private socket).
* **Money**: backend decimal strings are displayed verbatim (grouped); anything computed (order value, equity return) uses `BigInt` minor units
  (`src/lib/money.js`). `Number` appears only when handing values to chart libraries.
* **Auth**: tokens in `localStorage`; single-flight silent refresh 60 s before expiry and once on any 401 (`src/lib/auth.js`, `api.js`).

## Backend contracts consumed

REST (all via gateway): `auth/{login,register,refresh,logout}`, `users/me`, `account/balance`, `market/{exchanges,instruments,quotes,candles,sessions}`,
`matching/book/{exchange}/{symbol}`, `orders` (POST with `Idempotency-Key`, GET, GET/{id}, DELETE/{id}), `portfolio/{summary,positions,trades,performance,snapshots,reconcile}`,
`notifications`, `analytics/{indicators,risk,regime,strategies,backtests,comparisons,reports,scenarios}`.
Admin: `GET /status`, `POST /start|stop|pause|resume|scenario|shock|reset`, `PUT /speed`, `PUT /instruments/{id}` (full config re-sent).
WebSocket: `/ws/v1/market` (`quote.updated`, `orderbook.updated`, `candle.updated`, `market.scenario.changed`, `market.session.changed`; channels `quotes|orderbook|candles|status`),
`/ws/v1/orders` (`trading.orders.*`), `/ws/v1/portfolio` (`trading.positions.updated`, `trading.account.updated`, `trading.risk.alerts`, `trading.trades.executed`).

## Testing status (measured)

* `npm run test:web` — 6 files, 27 tests passing (money, Prometheus parsing/rates, WebSocket batching/reconnect/resubscribe, API client incl. 401-refresh and admin routing, DataTable/Async/Seg, order ticket validation and submission).
* `npm run build:web` and `npm run lint:web` — clean.
* UI smoke test in a real browser against a **mock gateway** (not the real backend): all pages render without console errors; charts, indicator panes,
  live ticks, backtest result and mobile width (375 px, no horizontal page overflow) were checked. This surfaced and fixed two real bugs
  (`Async` evaluated `isEmpty(null)` before the first fetch; chart data could be dropped when it arrived before the chart library loaded).
* **Not done:** Playwright end-to-end tests and a run against the live 12-service stack — Docker was not available when this was written.
  `./scripts/verify-phase10.sh live` covers the gateway-level integrity checks once the stack is up. No frame-rate or latency figures are claimed for the UI.

## Known limitations / remaining integration issues

* Watchlists are per-browser (`localStorage`); there is no backend watchlist API.
* The tape shows quote ticks from `/ws/v1/market`; user-scoped executions are the only trades the gateway publishes, so there is no market-wide trade tape.
* Candle/indicator alignment assumes `analytics-service` and the candle request see the same window (aligned from the newest bar); a new candle landing between the two calls can shift overlays by one bar until the next refresh.
* Market `activity` and `account` WebSocket channels are not used.
* Tokens live in `localStorage` (see `docs/security/audit.md` F-6); the Admin key is kept in `sessionStorage`.
* The gateway returns instruments from `market-data-api` without per-instrument open/closed state; the UI shows exchange-level session state only.

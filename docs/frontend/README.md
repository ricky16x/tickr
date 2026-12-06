# Frontend Trading Workstation

Web trading workstation built in `frontend/trading-dashboard/` using Next.js 15 (App Router), React 19, **TypeScript (`strict: true`)**, Tailwind CSS 4, and `lightweight-charts` v5 canvas rendering. Client requests communicate exclusively with `api-gateway` (REST + WebSocket) and, from the `/admin` workspace only, `market-admin-service`.

## Build, Lint, Test & Run

```bash
npm install                 # Workspace root dependency installation
npm run dev:web             # Development server on http://localhost:3000
npm run build:web           # Production bundle compilation
npm run lint:web            # ESLint verification (next/typescript rules)
npm run test:web            # Vitest unit and component test suite (36 tests)
npm --workspace=frontend/trading-dashboard run typecheck  # tsc --noEmit verification
```

### Environment Variables

| Variable | Default | Description |
|---|---|---|
| `TICKR_GATEWAY_URL` | `http://127.0.0.1:8080` | Next.js `/gw/*` rewrite target |
| `TICKR_ADMIN_URL` | `http://127.0.0.1:8084` | Next.js `/admin-api/*` rewrite target (admin workspace only) |
| `NEXT_PUBLIC_WS_URL` | `ws(s)://<host>:8080` | WebSocket origin inlined at build time |
| `TICKR_OBS_HOST` / `TICKR_OBS_HOSTS` | `127.0.0.1` / `—` | Upstream host mapping used by `/api/obs/[port]/[kind]` readiness and metrics probes |
| `NEXT_OUTPUT=standalone` | `—` | Emits standalone server output for container packaging |

Because `api-gateway` operates without permissive cross-origin headers, browser API requests execute against same-origin Next.js rewrites (`/gw/*` -> `api-gateway`, `/admin-api/*` -> `market-admin-service`), while WebSocket connections stream directly from the gateway (`?token=<JWT>` for authenticated channels).

## Application Workspaces

| Route | Functionality | Backend Endpoints |
|---|---|---|
| `/overview` | Multi-currency account summary, equity curve, sessions, top movers, notifications, risk alerts | `portfolio/summary`, `portfolio/performance`, `market/sessions`, `notifications`, WS |
| `/markets` | Exchange (`NSE-SIM`/`US-SIM`) and sector instrument explorer with live quotes | `market/instruments`, `market/quotes/{symbol}`, WS `quotes` |
| `/trading` | Resizable candlestick + volume chart (`1m`–`1d`), `OHLCV` crosshair HUD, live rolling `MA` (`5`/`9`/`20`/`50`) + `SMA`/`EMA`/`Bollinger` overlays, `RSI`/`MACD` sub-panes, draggable chart/book/ticket splitters (`Reset size`), click-to-fill order book depth ladder, tick tape, order ticket (`+1`/`+5`/`+10` & `Bid`/`Last`/`Ask` chips), `Trading Info ?` glossary modal, open orders, positions | `market/candles`, `analytics/indicators`, `matching/book`, `orders`, `portfolio/positions`, WS feeds |
| `/portfolio` | Multi-currency balances, equity and cumulative return curves, holdings P&L, settled trades, snapshot capture, reconciliation trigger | `portfolio/*` |
| `/orders` | Filterable order blotter, chronological order event timeline, cancellation control | `orders`, `orders/{id}`, `DELETE orders/{id}` |
| `/watchlists` | Browser-persisted custom watchlists with real-time quote streaming | WS `quotes` |
| `/strategy-lab` | Strategy configuration (`MA_CROSSOVER`, `RSI_MEAN_REVERSION`), deterministic backtest execution, synchronized equity + underwater drawdown chart, Sharpe-ranked comparisons, market regime & risk diagnostics, stress scenarios, reports | `analytics/*` |
| `/admin` | Simulation lifecycle controls, speed multiplier, scenario selection, shock injection, instrument activation toggles, confirmed reset | `market-admin-service` (`X-Admin-API-Key`) |
| `/observatory` | Real-time `/readyz` and Prometheus `/metrics` telemetry across all 12 backend services (rate, latency, Kafka throughput, goroutines, RSS, canvas sparklines), WebSocket link status, risk alerts, notification delivery log | `/api/obs/[port]/[kind]`, `notifications`, WS |
| `/login` | Registration and authentication with client validation | `auth/*` |

Keyboard shortcuts: `/` opens global symbol search, `B` / `S` toggles order side, `Q` focuses order quantity, `Esc` closes dialogs.

## Architecture & Performance Guarantees

- **Design Tokens & Tactile Controls (`src/app/globals.css`, `src/components/ui.tsx`)**: Matte obsidian dark palette (`#090B0E` canvas, `#10141B` surface, `1px` `#1E2631` dividers), monospace `tabular-nums` right-aligned numeric formatting, fixed 24 px table rows, zero decorative blurs/gradients, `touch-action: manipulation`, and `0ms` active-press feedback paired with draggable `.splitter-h` / `.splitter-v` resize handles persisted in `localStorage`.
- **Frame-Coalesced WebSockets (`src/lib/ws.ts`)**: `ManagedSocket` buffers incoming WebSocket frames and flushes once per `requestAnimationFrame` (~16 ms) with exponential backoff reconnection (`250 ms` -> `8 s`) and automatic subscription restoration.
- **Granular External Stores (`src/lib/hooks.ts`)**: Live quotes, depth books, tape entries, and streaming candles reside in keyed stores consumed via `useSyncExternalStore` so rapid ticks update only matching cells without triggering form or table re-renders.
- **Hardware-Accelerated Charts**: Financial time-series, depth, comparison bars, and observatory sparklines render via `lightweight-charts` canvas instances (resized explicitly via `ResizeObserver`) or DPR-scaled `<canvas>` elements (`src/components/charts.tsx`, `src/features/trading/CandleChart.tsx`).
- **Fixed-Point Monetary Safety (`src/lib/money.ts`)**: Decimal strings from backend APIs display verbatim; client calculations (`notionalMinor`, percentage return) execute strictly in `BigInt` integer minor units (`Number` conversion is confined strictly to chart display series).
- **Request Cancellation & Auth Refresh**: `useFetch` attaches `AbortController` to cancel superseded requests on rapid navigation; `src/lib/auth.ts` schedules single-flight token refresh 60 s prior to expiration and retries once transparently on `401`.

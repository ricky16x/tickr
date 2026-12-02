# Realtime Protocol, Error Model and Client Conventions

Complements [README.md](README.md) (endpoint inventory). Everything here is observable in the gateway code
(`apps/trading-platform/api-gateway/internal/{server,ws}`) and is what the web client in `frontend/trading-dashboard` implements.

## REST conventions

* Base URL: `http://<host>:8080` (gateway). Browsers use the same-origin `/gw/*` proxy because the gateway has no CORS layer.
* Auth: `Authorization: Bearer <access JWT>` (15 min). `POST /api/v1/auth/refresh {refresh_token}` rotates both tokens (refresh tokens are single-use).
* **Money**: responses give decimal strings (`"2945.00"`) plus integer minor units (`*_minor`, scale 2). Requests accept `limit_price`/`stop_price` as decimal
  strings or `*_minor` integers. Never accumulate money in floating point.
* **Idempotency**: `POST /api/v1/orders` requires `Idempotency-Key` (or `idempotency_key` in the body). Re-sending the same key with the same body returns the
  original order; reuse with a different body is rejected.
* Error envelope (all Go services and the gateway):

  ```json
  { "error": { "code": "INVALID_ARGUMENT", "message": "limit_price must align to tick size" } }
  ```

  Codes map to HTTP status through `pkg/errors` (`INVALID_ARGUMENT`→400, `UNAUTHORIZED`→401, `FORBIDDEN`→403, `NOT_FOUND`→404, `ALREADY_EXISTS`/`CONFLICT`→409, `UNAVAILABLE`→503, …).
  The C++ analytics service returns `{ "error": … }` with 400/404/413 for validation, missing resources and oversized (>2 MiB) bodies.
* List endpoints return an object with the collection under a named key (`orders`, `positions`, `trades`, `snapshots`, `notifications`, `instruments`, `candles`,
  `quotes`, `sessions`, `strategies`, `backtests`, `comparisons`, `reports`, `scenarios`) and `total`/`pagination` where paged. Candles are returned **newest first**.

## WebSocket protocol (`/ws/v1/market`, `/ws/v1/orders`, `/ws/v1/portfolio`)

* Handshake: `ws://<host>:8080/ws/v1/…`. Private feeds require a valid access token as `Authorization: Bearer …` or `?token=…` (401 otherwise).
  `/ws/v1/market` is public; a token additionally enables the protected `account` channel.
* First frame: `{"type":"connection.ack","version":1,"data":{"client_id":"…","authenticated":bool}}`.
* Client commands (JSON text frames):

  ```json
  {"action":"subscribe","channels":["quotes","orderbook","candles"],"instruments":["RELIANCE","TCS"]}
  {"action":"unsubscribe","channels":["quotes"],"instruments":["TCS"]}
  {"action":"ping"}
  ```

  Channels: `quotes`, `orderbook`, `candles`, `activity`, `status`, `account` (protected). `instruments` omitted or `["*"]` = all. Unknown actions/channels get an
  `error` event. Symbols are matched case-insensitively.
* Server events share one envelope: `{type, version, event_id, instrument_id, sequence, timestamp, data}`.

  | `type` | `data` (decimal strings) |
  |--------|--------------------------|
  | `quote.updated` | `exchange_id, symbol, currency, last_price, bid_price, ask_price, price_change, change_percent, volume, scenario, is_stale` |
  | `orderbook.updated` | `exchange_id, symbol, bids[{price,quantity,is_synthetic}], asks[…]` |
  | `candle.updated` | `interval, open_time, end_time, open, high, low, close, volume, tick_count` |
  | `market.scenario.changed`, `market.session.changed` | scenario / session payload (channel `status`) |
  | `trading.orders.accepted|updated|cancelled` | order payload (private) |
  | `trading.positions.updated`, `trading.account.updated`, `trading.risk.alerts`, `trading.trades.executed` | portfolio payloads (private, owner-scoped) |

* Back-pressure: each client has a bounded send queue; a slow consumer loses frames instead of stalling others, so clients must treat events as hints and re-read
  REST state after reconnecting (the web client does). Private events are pushed to every private socket of the user without a `subscribe`; the gateway sends each
  event to **all** of that user's private sockets, so a client holding both `/orders` and `/portfolio` sockets should consume only the relevant family from each.
* Reconnect with exponential backoff (250 ms → 8 s) and re-send subscriptions.

## Admin API (market-admin-service, `:8084`, not exposed through the gateway)

`X-Admin-API-Key: <ADMIN_API_KEY>` or `Authorization: Bearer <HS256 JWT signed with ADMIN_JWT_SECRET, role=admin>`; fail-closed (503) when neither secret is configured.
User access tokens are signed with a different secret and are not accepted.
`PUT /api/v1/admin/simulation/instruments/{id}` replaces the instrument configuration (`trading_status`, `volatility_annual_bps`, `drift_annual_bps`,
`tick_size_minor`, `lot_size`) — send the full object, omitted numeric fields become 0.

## Observability endpoints (every service)

`GET /healthz` (liveness), `GET /readyz` (readiness incl. dependencies), `GET /metrics` (Prometheus text: `tickr_http_requests_total{method,path,status,service}`,
`tickr_http_request_duration_seconds`, `tickr_kafka_messages_published_total`, Go/process collectors; the C++ service exposes `analytics_*` counters).

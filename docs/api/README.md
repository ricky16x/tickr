# API & Service Contracts

## Public Market Data REST API (`market-data-api`, default `:8083`)

- `GET /api/v1/market/exchanges`
- `GET /api/v1/market/instruments` (optional `?exchange=NSE-SIM|US-SIM&status=ACTIVE`)
- `GET /api/v1/market/instruments/{symbol}`
- `GET /api/v1/market/quotes/{symbol}`
- `GET /api/v1/market/quotes/{symbol}/history` (optional `?limit=100&from=<RFC3339>&to=<RFC3339>&offset=0`)
- `GET /api/v1/market/candles/{symbol}` (optional `?interval=1m|5m|15m|30m|1h|1d&limit=100&from=<RFC3339>&to=<RFC3339>`)
- `GET /api/v1/market/orderbook/{symbol}` (optional `?depth=5`)
- `GET /api/v1/market/sessions`

## API Gateway & Real-Time Streaming (`api-gateway`, default `:8080`)

- `GET /ws/v1/market` — Versioned WebSocket protocol (`subscribe`, `unsubscribe`, `ping` on channels `quotes`, `orderbook`, `candles`, `activity`, `status`; protected `account` channel requires valid JWT via `Authorization: Bearer` or `?token=`).
- `/api/v1/market/*` — Proxied to `market-data-api`.
- `/api/v1/auth/*` — Proxied to `user-service`.
- `GET /api/v1/users/me` — Authenticated user profile, roles, preferences, and simulated trading accounts (JWT required).
- `GET /api/v1/account/balance` — Authenticated `INR`/`USD` cash balances (`available`, `reserved`, `total` as decimal strings + minor units; user ID derived strictly from JWT `sub`).

## User & Auth Service (`user-service`, HTTP `:8085`, gRPC `:9085`)

- `POST /api/v1/auth/register` — Creates user (`USER` role forced), initializes preferences, creates `INR` & `USD` accounts, and provisions initial ledger funding via `LedgerService/CreateAccount`.
- `POST /api/v1/auth/login` — Rate-limited credential verification returning access + refresh tokens.
- `POST /api/v1/auth/refresh` — Atomic refresh token rotation (revoked token reuse invalidates active sessions).
- `POST /api/v1/auth/logout` — Revokes refresh token (or all sessions with `all_sessions: true`).
- `GET /api/v1/users/me` — Authenticated profile endpoint.
- `GET /api/v1/admin/users/{id}` — Admin-only (`ADMIN` role required).

## Protected Market Admin REST API (`market-admin-service`, default `:8084`)

Requires `Authorization: Bearer <admin-HS256-JWT>` or `X-Admin-API-Key: <ADMIN_API_KEY>`:

- `GET /api/v1/admin/simulation/status`
- `POST /api/v1/admin/simulation/start`
- `POST /api/v1/admin/simulation/stop`
- `POST /api/v1/admin/simulation/pause`
- `POST /api/v1/admin/simulation/resume`
- `PUT /api/v1/admin/simulation/speed` (`{"speed_multiplier": 2.0}`)
- `POST /api/v1/admin/simulation/scenario` (`{"scenario": "BULL_MARKET"}`)
- `POST /api/v1/admin/simulation/shock` (`{"exchange_id":"NSE-SIM","symbol":"RELIANCE","shock_bps":-500,"reason":"..."}`)
- `PUT /api/v1/admin/simulation/instruments/{id}`
- `POST /api/v1/admin/simulation/reset`

## Internal gRPC Contracts (`shared/proto/`)

- `MarketDataService` ([market_data.proto](../../shared/proto/market/v1/market_data.proto))
- `InstrumentService` ([instrument.proto](../../shared/proto/market/v1/instrument.proto))
- `MarketControlService` ([market_control.proto](../../shared/proto/market/v1/market_control.proto))
- `UserService` ([user.proto](../../shared/proto/user/v1/user.proto))
- `OrderService` ([order.proto](../../shared/proto/order/v1/order.proto)) — Phase 5
- `MatchingService` ([matching.proto](../../shared/proto/matching/v1/matching.proto)) — Phase 6
- `LedgerService` ([ledger.proto](../../shared/proto/ledger/v1/ledger.proto)) — Implemented (Phase 4)
- `AnalyticsService` ([analytics.proto](../../shared/proto/analytics/v1/analytics.proto)) — Phase 8

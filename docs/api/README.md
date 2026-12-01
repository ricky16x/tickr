# API & Service Contracts

> WebSocket protocol, error model and client conventions: [realtime-and-errors.md](realtime-and-errors.md).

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
- `POST /api/v1/orders`, `GET /api/v1/orders`, `GET /api/v1/orders/{id}`, `DELETE /api/v1/orders/{id}` — Authenticated proxy to `order-service` injecting verified `X-Verified-User-ID` strictly from JWT `sub` while stripping untrusted client identity headers.
- `GET /api/v1/matching/book/{exchange}/{symbol}` — Public combined user + synthetic order-book depth snapshot via `MatchingService/GetBookSnapshot`.
- `GET /ws/v1/orders` — Authenticated user-isolated WebSocket stream delivering real-time `trading.orders.accepted`, `trading.orders.updated`, and `trading.orders.cancelled` events.
- `GET /api/v1/portfolio/*` & `GET /api/v1/notifications` — Authenticated proxies injecting `X-Verified-User-ID` strictly from JWT `sub` to `portfolio-service` and `notification-service`.
- `/api/v1/analytics/*` — Authenticated proxy injecting `X-Verified-User-ID` strictly from JWT `sub` to `analytics-service` (`:8091`).
- `GET /ws/v1/portfolio` — Authenticated user-isolated WebSocket stream delivering real-time `trading.positions.updated`, `trading.account.updated`, `trading.risk.alerts`, and user-scoped `trading.trades.executed` events.

## Analytics & Backtesting Service (`analytics-service`, HTTP `:8091`)

- `POST /api/v1/analytics/indicators` — Computes `SMA`, `EMA`, `RSI`, `MACD`, and Bollinger Bands on supplied `prices`/`candles` or candles fetched from `market-data-api` (`symbol`, `interval`, `limit`).
- `POST /api/v1/analytics/risk` — Computes total/annualized return, annualized volatility, Sharpe ratio, Sortino ratio, max drawdown, historical VaR, optional benchmark correlation, and volume/VWAP statistics.
- `POST /api/v1/analytics/regime` — Classifies market regime (`BULL`/`BEAR`/`CRASH`/`HIGH_VOLATILITY`/`NORMAL`) and trend slope.
- `POST /api/v1/analytics/strategies` & `GET /api/v1/analytics/strategies` — Persists and lists user-scoped `MA_CROSSOVER` / `RSI_MEAN_REVERSION` strategy definitions in MongoDB `strategy_definitions`.
- `POST /api/v1/analytics/backtests`, `GET /api/v1/analytics/backtests`, & `GET /api/v1/analytics/backtests/{id}` — Executes deterministic strategy backtests with fees, slippage, and stop-loss/take-profit rules, persisting bounded results to `backtest_runs` and summaries to `analytics_reports`.
- `POST /api/v1/analytics/comparisons` & `GET /api/v1/analytics/comparisons` — Ranks >=2 completed runs owned by the user by Sharpe ratio and stores results in `strategy_comparisons`.
- `GET /api/v1/analytics/reports` — Lists generated user `analytics_reports`.
- `POST /api/v1/analytics/scenarios` & `GET /api/v1/analytics/scenarios` — Persists and lists scenario stress configurations in `simulation_scenarios`.

## Portfolio Service (`portfolio-service`, HTTP `:8089`, gRPC `:9089`)

- `GET /api/v1/portfolio/summary` — Authoritative cash balances (`cash_available`, `cash_reserved`, `cash_total`), holdings market value, cost basis, realized/unrealized P&L, and total equity per currency (decimal strings + minor units).
- `GET /api/v1/portfolio/positions` — Holdings per instrument (`total_quantity`, `reserved_quantity`, `available_quantity`, `avg_cost`, `market_price`, `realized_pnl`, `unrealized_pnl`).
- `GET /api/v1/portfolio/trades` — Paginated settled/pending trade execution history (`?instrument_id=&limit=&offset=`).
- `GET /api/v1/portfolio/performance` — Historical `portfolio_snapshots` series (`?currency=&limit=`).
- `POST /api/v1/portfolio/snapshots` — Captures durable valuation snapshots for the authenticated user.
- `POST /api/v1/portfolio/reconcile` — Runs trade settlement recovery (`repair=true` default) and portfolio + ledger consistency reconciliation.

## Notification Service (`notification-service`, HTTP `:8090`)

- `GET /api/v1/notifications` — Paginated user notification delivery history (`EMAIL` / `PUSH`) with status (`QUEUED`, `SENT`, `FAILED`, `DEAD_LETTERED`).

## Order Management Service (`order-service`, HTTP `:8087`, gRPC `:9087`)

- `POST /api/v1/orders` — Requires `Idempotency-Key` header (or `idempotency_key` body field); accepts `exchange_id`, `symbol`, `side` (`BUY`|`SELL`), `order_type` (`MARKET`|`LIMIT`|`STOP_MARKET`|`STOP_LIMIT`), `time_in_force` (`DAY`|`GTC`|`IOC`|`FOK`), `quantity`, and decimal strings (`limit_price`/`stop_price`) or minor units (`limit_price_minor`/`stop_price_minor`).
- `GET /api/v1/orders` — Paginated user order history (`?status=&instrument_id=&limit=&offset=`).
- `GET /api/v1/orders/{id}` — Order state + chronological `events` audit trail.
- `DELETE /api/v1/orders/{id}` — Transitions open/partially filled orders through `PENDING_CANCEL` and dispatches matching cancellation cleanly.

## Matching Engine (`matching-engine`, HTTP `:8088`, gRPC `:9088`)

- Internal gRPC `MatchingService`: `EnqueueCommand` (`SUBMIT`, `CANCEL`, `MODIFY`, `EXPIRE`, `PRICE_TICK`, `SYNTHETIC_BOOK`), `UpdateSyntheticBook`, `EvaluatePriceTick`, and `GetBookSnapshot`.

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
- `OrderService` ([order.proto](../../shared/proto/order/v1/order.proto)) — Implemented (Phase 5)
- `MatchingService` ([matching.proto](../../shared/proto/matching/v1/matching.proto)) — Implemented (Phase 6)
- `LedgerService` ([ledger.proto](../../shared/proto/ledger/v1/ledger.proto)) — Implemented (Phases 4 & 7, includes `CreditTradeProceeds`)
- `PortfolioService` ([portfolio.proto](../../shared/proto/portfolio/v1/portfolio.proto)) — Implemented (Phase 7)
- `AnalyticsService` ([analytics.proto](../../shared/proto/analytics/v1/analytics.proto)) — Schema contract defined; HTTP/JSON transport implemented in `analytics-service` (`:8091`) behind `api-gateway` (C++ `libgrpc++` not present on host)

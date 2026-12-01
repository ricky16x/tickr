# TICKR Analytics Service (`apps/analytics-service`)

High-performance **C++20** computational analytics, risk-metrics, technical-indicator, backtesting, and MongoDB persistence service for TICKR (Phase 8).

## Capabilities

- **Technical Indicators** (`include/indicators/technical_indicators.hpp`):
  - Simple Moving Average (`SMA`)
  - Exponential Moving Average (`EMA`, seeded by initial SMA)
  - Relative Strength Index (`RSI`, Wilder's smoothed averages)
  - Moving Average Convergence Divergence (`MACD` line, signal line, histogram)
  - Bollinger Bands (`middle`, `upper`, `lower`, `bandwidth`, `percent_b`)
- **Risk & Statistical Metrics** (`include/risk/risk_metrics.hpp`):
  - Total Return %, Annualized Return %, Annualized Volatility %
  - Sharpe Ratio, Sortino Ratio, Maximum Drawdown %, Historical Value at Risk (VaR)
  - Pearson Correlation (`compute_correlation`), Volume Statistics & VWAP (`analyze_volume`), Trend & Volatility Regime Classification (`analyze_trend_and_regime`)
- **Strategy Backtesting & Comparison** (`include/backtesting/backtest_engine.hpp`):
  - `MA_CROSSOVER` (SMA or EMA crossover) and `RSI_MEAN_REVERSION`
  - Realistic commission bps (`fee_bps`), slippage bps (`slippage_bps`), optional `stop_loss_pct` and `take_profit_pct`
  - Equity curve with drawdown tracking (`equity_curve`), periodic returns, profit factor, win rate, and Sharpe-ranked comparison (`compare_backtest_runs`)
- **Native MongoDB Persistence** (`include/persistence/mongo_client.hpp`, `bson.hpp`):
  - Native C++20 BSON codec + `OP_MSG` client with OpenSSL `SCRAM-SHA-256` authentication
  - Persists to strict `$jsonSchema`-validated collections in `tickr_analytics`: `strategy_definitions`, `backtest_runs` (with bounded <=500 equity-curve samples to stay compact), `strategy_comparisons`, `analytics_reports`, and `simulation_scenarios`
  - Strict domain boundary: never touches authoritative PostgreSQL financial/order/ledger tables (`tickr_trading`, `tickr_ledger`)
- **HTTP/JSON API & Observability** (`include/transport/http_server.hpp`):
  - Listens on `ANALYTICS_HTTP_ADDR` (default `:8091`), proxied behind `api-gateway` `/api/v1/analytics/*` with JWT verification (`X-Verified-User-ID`)
  - Operational endpoints: `GET /healthz`, `GET /readyz` (pings MongoDB), `GET /metrics` (Prometheus exposition format)

## Build, Test & Static Analysis

```bash
make cpp-build
make cpp-test
make cpp-lint
```

Live MongoDB integration test (against `tickr_analytics` schema validators):

```bash
TICKR_INTEGRATION_TESTS=1 ctest --test-dir apps/analytics-service/build --output-on-failure
```

## Transport & Known Host Constraints

- On hosts without `protoc`, `grpc_cpp_plugin`, `libgrpc++`, and `libprotobuf` installed, the service exposes its REST/JSON HTTP server (`:8091`) directly behind `api-gateway` (`/api/v1/analytics/*`) rather than building a C++ gRPC server for [analytics.proto](../../shared/proto/analytics/v1/analytics.proto).

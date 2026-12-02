# TICKR Analytics Service (`apps/analytics-service`)

High-performance **C++20** computational analytics, risk-metrics, technical-indicator, backtesting, and MongoDB document persistence engine.

## Capabilities

- **Technical Indicators** (`include/indicators/technical_indicators.hpp`):
  - Simple Moving Average (`SMA`)
  - Exponential Moving Average (`EMA`, seeded by initial SMA)
  - Relative Strength Index (`RSI`, Wilder's smoothed averages)
  - Moving Average Convergence Divergence (`MACD` line, signal line, histogram)
  - Bollinger Bands (`middle`, `upper`, `lower`, `bandwidth`, `percent_b`)
- **Risk & Statistical Metrics** (`include/risk/risk_metrics.hpp`):
  - Total Return %, Annualized Return %, Annualized Volatility %
  - Sharpe Ratio, Sortino Ratio, Maximum Drawdown %, Historical Value at Risk (`VaR`)
  - Pearson Correlation (`compute_correlation`), Volume Statistics & VWAP (`analyze_volume`), Trend & Volatility Regime Classification (`analyze_trend_and_regime`)
- **Strategy Backtesting & Comparison** (`include/backtesting/backtest_engine.hpp`):
  - `MA_CROSSOVER` (SMA or EMA crossover) and `RSI_MEAN_REVERSION` strategies
  - Realistic commission (`fee_bps`), slippage (`slippage_bps`), `stop_loss_pct`, and `take_profit_pct` execution rules
  - Equity curve with drawdown tracking (`equity_curve`), trade history, profit factor, win rate, and Sharpe-ranked comparison (`compare_backtest_runs`)
- **Native MongoDB Persistence** (`include/persistence/mongo_client.hpp`, `bson.hpp`):
  - Native C++20 BSON codec and `OP_MSG` client with OpenSSL `SCRAM-SHA-256` authentication
  - Persists to schema-validated collections in `tickr_analytics`: `strategy_definitions`, `backtest_runs` (bounded to at most 500 sampled `equity_curve` points), `strategy_comparisons`, `analytics_reports`, and `simulation_scenarios`
  - Strict domain boundary: maintains no write path to authoritative PostgreSQL financial or trading tables
- **HTTP/JSON Interface & Telemetry** (`include/transport/http_server.hpp`):
  - Bounded worker-pool HTTP server on `ANALYTICS_HTTP_ADDR` (default `:8091`), proxied through `api-gateway` (`/api/v1/analytics/*`) with `X-Verified-User-ID` enforcement
  - Operational endpoints: `GET /healthz`, `GET /readyz` (MongoDB connectivity probe), and `GET /metrics` (Prometheus exposition format)

## Build, Verification & Static Analysis

```bash
make cpp-build
make cpp-test
make cpp-lint
```

Live MongoDB schema validation integration test:

```bash
TICKR_INTEGRATION_TESTS=1 ctest --test-dir apps/analytics-service/build --output-on-failure
```

## Transport Note

The C++ service exposes its HTTP/JSON interface (`:8091`) directly behind `api-gateway` (`/api/v1/analytics/*`) using standard system libraries (`OpenSSL::Crypto`, `jsoncpp`, and `GTest`), enabling container and host builds without external C++ gRPC/Protobuf toolchain dependencies. See [analytics.proto](../../shared/proto/analytics/v1/analytics.proto).

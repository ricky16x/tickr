#pragma once

#include "backtesting/backtest_engine.hpp"
#include "market/market_data_client.hpp"
#include "persistence/mongo_client.hpp"

#include <atomic>
#include <cstdint>
#include <json/json.h>
#include <stdexcept>
#include <string>

namespace tickr::analytics {

class AnalyticsValidationError : public std::runtime_error {
 public:
  using std::runtime_error::runtime_error;
};

class AnalyticsNotFoundError : public std::runtime_error {
 public:
  using std::runtime_error::runtime_error;
};

struct AnalyticsTelemetry {
  std::uint64_t backtests_executed{0};
  std::uint64_t indicator_calls{0};
  std::uint64_t risk_calls{0};
  std::uint64_t comparisons_executed{0};
  std::uint64_t compute_duration_us_total{0};
};

class AnalyticsCoordinator {
 public:
  AnalyticsCoordinator(
      tickr::persistence::AnalyticsRepository& repo,
      tickr::market::MarketDataSource& market_data);

  [[nodiscard]] bool check_ready();

  [[nodiscard]] Json::Value compute_indicators(const Json::Value& req);
  [[nodiscard]] Json::Value compute_risk_metrics(const Json::Value& req);
  [[nodiscard]] Json::Value analyze_regime(const Json::Value& req);

  [[nodiscard]] Json::Value create_strategy(const std::string& owner_id, const Json::Value& req);
  [[nodiscard]] Json::Value list_strategies(const std::string& owner_id, std::int32_t limit = 50);

  [[nodiscard]] Json::Value run_backtest(const std::string& owner_id, const Json::Value& req);
  [[nodiscard]] Json::Value list_backtests(const std::string& owner_id, std::int32_t limit = 50);
  [[nodiscard]] Json::Value get_backtest(const std::string& owner_id, const std::string& run_id);

  [[nodiscard]] Json::Value compare_strategies(const std::string& owner_id, const Json::Value& req);
  [[nodiscard]] Json::Value list_comparisons(const std::string& owner_id, std::int32_t limit = 50);

  [[nodiscard]] Json::Value list_reports(const std::string& owner_id, std::int32_t limit = 50);

  [[nodiscard]] Json::Value create_scenario(const std::string& owner_id, const Json::Value& req);
  [[nodiscard]] Json::Value list_scenarios(const std::string& owner_id, std::int32_t limit = 50);

  [[nodiscard]] AnalyticsTelemetry telemetry() const noexcept;

 private:
  [[nodiscard]] std::vector<tickr::market::Candle> resolve_candles(const Json::Value& req) const;
  [[nodiscard]] std::vector<double> resolve_prices(const Json::Value& req) const;

  tickr::persistence::AnalyticsRepository& repo_;
  tickr::market::MarketDataSource& market_data_;
  tickr::backtesting::BacktestEngine engine_;

  std::atomic<std::uint64_t> backtests_executed_{0};
  std::atomic<std::uint64_t> indicator_calls_{0};
  std::atomic<std::uint64_t> risk_calls_{0};
  std::atomic<std::uint64_t> comparisons_executed_{0};
  std::atomic<std::uint64_t> compute_duration_us_total_{0};
};

} // namespace tickr::analytics

#pragma once

#include <cstdint>
#include <span>
#include <string>

namespace tickr::risk {

struct PerformanceMetrics {
  double total_return_pct{0.0};
  double annualized_return_pct{0.0};
  double annualized_volatility_pct{0.0};
  double sharpe_ratio{0.0};
  double sortino_ratio{0.0};
  double max_drawdown_pct{0.0};
  double value_at_risk_95_pct{0.0};
};

struct VolumeStatistics {
  std::int64_t total_volume{0};
  double mean_volume{0.0};
  double stddev_volume{0.0};
  std::int64_t min_volume{0};
  std::int64_t max_volume{0};
  double vwap{0.0};
};

struct RegimeAnalysis {
  std::string regime{"NORMAL"};
  std::string trend{"SIDEWAYS"};
  double drift_annualized_pct{0.0};
  double volatility_annualized_pct{0.0};
  double slope_per_bar{0.0};
  double recent_drawdown_pct{0.0};
};

[[nodiscard]] double compute_total_return_pct(std::span<const double> equity_curve) noexcept;

[[nodiscard]] double compute_annualized_return_pct(
    std::span<const double> equity_curve,
    double periods_per_year = 252.0) noexcept;

[[nodiscard]] double compute_max_drawdown_pct(std::span<const double> equity_curve) noexcept;

[[nodiscard]] double compute_volatility(
    std::span<const double> periodic_returns,
    double periods_per_year = 252.0) noexcept;

[[nodiscard]] double compute_sharpe_ratio(
    std::span<const double> periodic_returns,
    double risk_free_rate_annual = 0.0,
    double periods_per_year = 252.0) noexcept;

[[nodiscard]] double compute_sortino_ratio(
    std::span<const double> periodic_returns,
    double risk_free_rate_annual = 0.0,
    double periods_per_year = 252.0) noexcept;

[[nodiscard]] double compute_historical_var_pct(
    std::span<const double> periodic_returns,
    double confidence_level = 0.95);

[[nodiscard]] double compute_correlation(
    std::span<const double> series_a,
    std::span<const double> series_b);

[[nodiscard]] PerformanceMetrics evaluate_performance(
    std::span<const double> equity_curve,
    std::span<const double> periodic_returns,
    double risk_free_rate_annual = 0.0,
    double periods_per_year = 252.0);

[[nodiscard]] VolumeStatistics analyze_volume(
    std::span<const double> prices,
    std::span<const std::int64_t> volumes) noexcept;

[[nodiscard]] RegimeAnalysis analyze_trend_and_regime(
    std::span<const double> prices,
    double periods_per_year = 252.0) noexcept;

} // namespace tickr::risk

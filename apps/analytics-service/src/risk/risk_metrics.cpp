#include "risk/risk_metrics.hpp"

#include <algorithm>
#include <cmath>
#include <limits>
#include <numeric>
#include <stdexcept>
#include <vector>

namespace tickr::risk {

namespace {

[[nodiscard]] double compute_mean(std::span<const double> xs) noexcept {
  if (xs.empty()) {
    return 0.0;
  }
  const double sum = std::accumulate(xs.begin(), xs.end(), 0.0);
  return sum / static_cast<double>(xs.size());
}

[[nodiscard]] double compute_sample_stddev(std::span<const double> xs, double mean) noexcept {
  if (xs.size() < 2) {
    return 0.0;
  }
  double sq = 0.0;
  for (double x : xs) {
    const double d = x - mean;
    sq += d * d;
  }
  return std::sqrt(sq / static_cast<double>(xs.size() - 1));
}

} // namespace

double compute_total_return_pct(std::span<const double> equity_curve) noexcept {
  if (equity_curve.size() < 2 || equity_curve.front() <= 0.0) {
    return 0.0;
  }
  return ((equity_curve.back() - equity_curve.front()) / equity_curve.front()) * 100.0;
}

double compute_annualized_return_pct(std::span<const double> equity_curve, double periods_per_year) noexcept {
  if (equity_curve.size() < 2 || equity_curve.front() <= 0.0 || equity_curve.back() <= 0.0 || periods_per_year <= 0.0) {
    return 0.0;
  }
  const double total_factor = equity_curve.back() / equity_curve.front();
  const double num_periods = static_cast<double>(equity_curve.size() - 1);
  // Compounding a short intraday sample over a year can overflow; cap it so the result stays displayable.
  constexpr double kMaxAnnualizedPct = 1e6;
  return std::min((std::pow(total_factor, periods_per_year / num_periods) - 1.0) * 100.0, kMaxAnnualizedPct);
}

double compute_max_drawdown_pct(std::span<const double> equity_curve) noexcept {
  if (equity_curve.empty()) {
    return 0.0;
  }
  double peak = equity_curve.front();
  double max_dd = 0.0;
  for (double eq : equity_curve) {
    if (eq > peak) {
      peak = eq;
    }
    if (peak > 0.0) {
      const double dd = ((peak - eq) / peak) * 100.0;
      if (dd > max_dd) {
        max_dd = dd;
      }
    }
  }
  return max_dd;
}

double compute_volatility(std::span<const double> periodic_returns, double periods_per_year) noexcept {
  if (periodic_returns.size() < 2 || periods_per_year <= 0.0) {
    return 0.0;
  }
  const double mean = compute_mean(periodic_returns);
  const double sd = compute_sample_stddev(periodic_returns, mean);
  return sd * std::sqrt(periods_per_year);
}

double compute_sharpe_ratio(
    std::span<const double> periodic_returns,
    double risk_free_rate_annual,
    double periods_per_year) noexcept {
  if (periodic_returns.size() < 2 || periods_per_year <= 0.0) {
    return 0.0;
  }
  const double rf_period = risk_free_rate_annual / periods_per_year;
  std::vector<double> excess(periodic_returns.size());
  std::transform(periodic_returns.begin(), periodic_returns.end(), excess.begin(),
                 [rf_period](double r) noexcept { return r - rf_period; });
  const double mean = compute_mean(excess);
  const double sd = compute_sample_stddev(excess, mean);
  if (sd <= 1e-12) {
    return 0.0;
  }
  return (mean / sd) * std::sqrt(periods_per_year);
}

double compute_sortino_ratio(
    std::span<const double> periodic_returns,
    double risk_free_rate_annual,
    double periods_per_year) noexcept {
  if (periodic_returns.size() < 2 || periods_per_year <= 0.0) {
    return 0.0;
  }
  const double rf_period = risk_free_rate_annual / periods_per_year;
  double excess_sum = 0.0;
  double downside_sq_sum = 0.0;
  for (double r : periodic_returns) {
    const double diff = r - rf_period;
    excess_sum += diff;
    if (diff < 0.0) {
      downside_sq_sum += diff * diff;
    }
  }
  const double mean_excess = excess_sum / static_cast<double>(periodic_returns.size());
  const double downside_dev = std::sqrt(downside_sq_sum / static_cast<double>(periodic_returns.size()));
  if (downside_dev <= 1e-12) {
    return 0.0;
  }
  return (mean_excess / downside_dev) * std::sqrt(periods_per_year);
}

double compute_historical_var_pct(std::span<const double> periodic_returns, double confidence_level) {
  if (confidence_level <= 0.0 || confidence_level >= 1.0) {
    throw std::invalid_argument("VaR confidence level must lie in (0, 1)");
  }
  if (periodic_returns.empty()) {
    return 0.0;
  }
  std::vector<double> sorted(periodic_returns.begin(), periodic_returns.end());
  std::sort(sorted.begin(), sorted.end());

  const double alpha = 1.0 - confidence_level;
  const std::size_t idx = static_cast<std::size_t>(std::floor(alpha * static_cast<double>(sorted.size() - 1)));
  // Express loss as positive percentage when worst quantile is negative.
  return std::max(0.0, -sorted[idx] * 100.0);
}

double compute_correlation(std::span<const double> series_a, std::span<const double> series_b) {
  if (series_a.size() != series_b.size()) {
    throw std::invalid_argument("correlation series lengths must match");
  }
  if (series_a.size() < 2) {
    return 0.0;
  }
  const double mean_a = compute_mean(series_a);
  const double mean_b = compute_mean(series_b);

  double num = 0.0;
  double den_a = 0.0;
  double den_b = 0.0;
  for (std::size_t i = 0; i < series_a.size(); ++i) {
    const double da = series_a[i] - mean_a;
    const double db = series_b[i] - mean_b;
    num += da * db;
    den_a += da * da;
    den_b += db * db;
  }
  const double denom = std::sqrt(den_a * den_b);
  if (denom <= 1e-12) {
    return 0.0;
  }
  return std::clamp(num / denom, -1.0, 1.0);
}

PerformanceMetrics evaluate_performance(
    std::span<const double> equity_curve,
    std::span<const double> periodic_returns,
    double risk_free_rate_annual,
    double periods_per_year) {
  PerformanceMetrics out;
  out.total_return_pct = compute_total_return_pct(equity_curve);
  out.annualized_return_pct = compute_annualized_return_pct(equity_curve, periods_per_year);
  out.annualized_volatility_pct = compute_volatility(periodic_returns, periods_per_year) * 100.0;
  out.sharpe_ratio = compute_sharpe_ratio(periodic_returns, risk_free_rate_annual, periods_per_year);
  out.sortino_ratio = compute_sortino_ratio(periodic_returns, risk_free_rate_annual, periods_per_year);
  out.max_drawdown_pct = compute_max_drawdown_pct(equity_curve);
  out.value_at_risk_95_pct = compute_historical_var_pct(periodic_returns, 0.95);
  return out;
}

VolumeStatistics analyze_volume(
    std::span<const double> prices,
    std::span<const std::int64_t> volumes) noexcept {
  VolumeStatistics stats;
  if (volumes.empty()) {
    return stats;
  }
  std::int64_t min_v = std::numeric_limits<std::int64_t>::max();
  std::int64_t max_v = 0;
  double notional_sum = 0.0;
  for (std::size_t i = 0; i < volumes.size(); ++i) {
    const std::int64_t v = std::max<std::int64_t>(0, volumes[i]);
    stats.total_volume += v;
    min_v = std::min(min_v, v);
    max_v = std::max(max_v, v);
    if (i < prices.size() && prices[i] > 0.0) {
      notional_sum += prices[i] * static_cast<double>(v);
    }
  }
  stats.min_volume = min_v == std::numeric_limits<std::int64_t>::max() ? 0 : min_v;
  stats.max_volume = max_v;
  stats.mean_volume = static_cast<double>(stats.total_volume) / static_cast<double>(volumes.size());

  if (volumes.size() >= 2) {
    double sq = 0.0;
    for (std::int64_t v : volumes) {
      const double diff = static_cast<double>(std::max<std::int64_t>(0, v)) - stats.mean_volume;
      sq += diff * diff;
    }
    stats.stddev_volume = std::sqrt(sq / static_cast<double>(volumes.size() - 1));
  }
  if (stats.total_volume > 0) {
    stats.vwap = notional_sum / static_cast<double>(stats.total_volume);
  }
  return stats;
}

RegimeAnalysis analyze_trend_and_regime(std::span<const double> prices, double periods_per_year) noexcept {
  RegimeAnalysis res;
  if (prices.size() < 3) {
    return res;
  }

  std::vector<double> rets;
  rets.reserve(prices.size() - 1);
  for (std::size_t i = 1; i < prices.size(); ++i) {
    if (prices[i - 1] > 0.0 && prices[i] > 0.0) {
      rets.push_back((prices[i] - prices[i - 1]) / prices[i - 1]);
    }
  }
  if (rets.empty()) {
    return res;
  }

  const double mean_r = compute_mean(rets);
  res.drift_annualized_pct = mean_r * periods_per_year * 100.0;
  res.volatility_annualized_pct = compute_volatility(rets, periods_per_year) * 100.0;
  res.recent_drawdown_pct = compute_max_drawdown_pct(prices);

  // Least-squares linear regression slope normalized as % of initial price.
  const auto n = static_cast<double>(prices.size());
  const double mean_x = (n - 1.0) / 2.0;
  const double mean_y = compute_mean(prices);
  double num = 0.0;
  double den = 0.0;
  for (std::size_t i = 0; i < prices.size(); ++i) {
    const double dx = static_cast<double>(i) - mean_x;
    num += dx * (prices[i] - mean_y);
    den += dx * dx;
  }
  if (den > 1e-12) {
    res.slope_per_bar = num / den;
  }

  if (res.slope_per_bar > 0.001 * mean_y) {
    res.trend = "UPTREND";
  } else if (res.slope_per_bar < -0.001 * mean_y) {
    res.trend = "DOWNTREND";
  } else {
    res.trend = "SIDEWAYS";
  }

  if (res.recent_drawdown_pct >= 18.0 && res.drift_annualized_pct <= -15.0) {
    res.regime = "MARKET_CRASH";
  } else if (res.volatility_annualized_pct >= 35.0) {
    res.regime = "HIGH_VOLATILITY";
  } else if (res.drift_annualized_pct >= 12.0 && prices.back() > prices[prices.size() / 2] && res.recent_drawdown_pct >= 8.0) {
    res.regime = "RECOVERY_RALLY";
  } else if (res.drift_annualized_pct >= 10.0) {
    res.regime = "BULL_MARKET";
  } else if (res.drift_annualized_pct <= -10.0) {
    res.regime = "BEAR_MARKET";
  } else {
    res.regime = "NORMAL";
  }
  return res;
}

} // namespace tickr::risk

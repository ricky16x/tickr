#pragma once

#include <cstddef>
#include <span>
#include <vector>

namespace tickr::indicators {

struct MacdPoint {
  double macd_line{0.0};
  double signal_line{0.0};
  double histogram{0.0};
  bool valid{false};
};

struct BollingerPoint {
  double middle{0.0};
  double upper{0.0};
  double lower{0.0};
  double bandwidth{0.0};
  double percent_b{0.0};
  bool valid{false};
};

struct SeriesValue {
  double value{0.0};
  bool valid{false};
};

[[nodiscard]] std::vector<SeriesValue> compute_sma(std::span<const double> prices, std::size_t period);

[[nodiscard]] std::vector<SeriesValue> compute_ema(std::span<const double> prices, std::size_t period);

[[nodiscard]] std::vector<SeriesValue> compute_rsi(std::span<const double> prices, std::size_t period);

[[nodiscard]] std::vector<MacdPoint> compute_macd(
    std::span<const double> prices,
    std::size_t fast_period = 12,
    std::size_t slow_period = 26,
    std::size_t signal_period = 9);

[[nodiscard]] std::vector<BollingerPoint> compute_bollinger_bands(
    std::span<const double> prices,
    std::size_t period = 20,
    double num_std_dev = 2.0);

} // namespace tickr::indicators

#include "indicators/technical_indicators.hpp"

#include <cmath>
#include <cstddef>
#include <numeric>
#include <stdexcept>

namespace tickr::indicators {

std::vector<SeriesValue> compute_sma(std::span<const double> prices, std::size_t period) {
  if (period == 0) {
    throw std::invalid_argument("SMA period must be positive");
  }
  std::vector<SeriesValue> out(prices.size());
  if (prices.size() < period) {
    return out;
  }

  double window_sum = 0.0;
  for (std::size_t i = 0; i < prices.size(); ++i) {
    window_sum += prices[i];
    if (i >= period) {
      window_sum -= prices[i - period];
    }
    if (i + 1 >= period) {
      out[i] = SeriesValue{window_sum / static_cast<double>(period), true};
    }
  }
  return out;
}

std::vector<SeriesValue> compute_ema(std::span<const double> prices, std::size_t period) {
  if (period == 0) {
    throw std::invalid_argument("EMA period must be positive");
  }
  std::vector<SeriesValue> out(prices.size());
  if (prices.size() < period) {
    return out;
  }

  const double seed_sum = std::accumulate(
      prices.begin(),
      prices.begin() + static_cast<std::ptrdiff_t>(period),
      0.0);
  double prev_ema = seed_sum / static_cast<double>(period);
  out[period - 1] = SeriesValue{prev_ema, true};

  const double alpha = 2.0 / (static_cast<double>(period) + 1.0);
  for (std::size_t i = period; i < prices.size(); ++i) {
    prev_ema = (prices[i] - prev_ema) * alpha + prev_ema;
    out[i] = SeriesValue{prev_ema, true};
  }
  return out;
}

std::vector<SeriesValue> compute_rsi(std::span<const double> prices, std::size_t period) {
  if (period == 0) {
    throw std::invalid_argument("RSI period must be positive");
  }
  std::vector<SeriesValue> out(prices.size());
  if (prices.size() <= period) {
    return out;
  }

  double gain_sum = 0.0;
  double loss_sum = 0.0;
  for (std::size_t i = 1; i <= period; ++i) {
    const double delta = prices[i] - prices[i - 1];
    if (delta >= 0.0) {
      gain_sum += delta;
    } else {
      loss_sum -= delta;
    }
  }

  const double inv_p = 1.0 / static_cast<double>(period);
  double avg_gain = gain_sum * inv_p;
  double avg_loss = loss_sum * inv_p;

  auto calc_rsi = [](double g, double l) noexcept -> double {
    if (l <= 1e-12 && g <= 1e-12) {
      return 50.0;
    }
    if (l <= 1e-12) {
      return 100.0;
    }
    const double rs = g / l;
    return 100.0 - (100.0 / (1.0 + rs));
  };

  out[period] = SeriesValue{calc_rsi(avg_gain, avg_loss), true};
  const double smooth = static_cast<double>(period - 1);

  for (std::size_t i = period + 1; i < prices.size(); ++i) {
    const double delta = prices[i] - prices[i - 1];
    const double gain = delta > 0.0 ? delta : 0.0;
    const double loss = delta < 0.0 ? -delta : 0.0;
    avg_gain = (avg_gain * smooth + gain) * inv_p;
    avg_loss = (avg_loss * smooth + loss) * inv_p;
    out[i] = SeriesValue{calc_rsi(avg_gain, avg_loss), true};
  }
  return out;
}

std::vector<MacdPoint> compute_macd(
    std::span<const double> prices,
    std::size_t fast_period,
    std::size_t slow_period,
    std::size_t signal_period) {
  if (fast_period == 0 || slow_period == 0 || signal_period == 0 || fast_period >= slow_period) {
    throw std::invalid_argument("invalid MACD periods: require 0 < fast < slow and signal > 0");
  }
  const auto fast_ema = compute_ema(prices, fast_period);
  const auto slow_ema = compute_ema(prices, slow_period);

  std::vector<MacdPoint> out(prices.size());
  if (prices.size() < slow_period) {
    return out;
  }

  std::vector<double> macd_values;
  macd_values.reserve(prices.size() - (slow_period - 1));
  for (std::size_t i = slow_period - 1; i < prices.size(); ++i) {
    const double macd = fast_ema[i].value - slow_ema[i].value;
    out[i].macd_line = macd;
    macd_values.push_back(macd);
  }

  const auto signal = compute_ema(macd_values, signal_period);
  const std::size_t offset = slow_period - 1;
  for (std::size_t j = 0; j < signal.size(); ++j) {
    if (signal[j].valid) {
      out[offset + j].signal_line = signal[j].value;
      out[offset + j].histogram = out[offset + j].macd_line - signal[j].value;
      out[offset + j].valid = true;
    }
  }
  return out;
}

std::vector<BollingerPoint> compute_bollinger_bands(
    std::span<const double> prices,
    std::size_t period,
    double num_std_dev) {
  if (period == 0 || num_std_dev < 0.0) {
    throw std::invalid_argument("Bollinger period must be positive and std_dev non-negative");
  }
  std::vector<BollingerPoint> out(prices.size());
  if (prices.size() < period) {
    return out;
  }

  for (std::size_t i = period - 1; i < prices.size(); ++i) {
    const std::size_t start = i + 1 - period;
    const double sum = std::accumulate(
        prices.begin() + static_cast<std::ptrdiff_t>(start),
        prices.begin() + static_cast<std::ptrdiff_t>(i + 1),
        0.0);
    const double mean = sum / static_cast<double>(period);

    double sq_diff_sum = 0.0;
    for (std::size_t k = start; k <= i; ++k) {
      const double diff = prices[k] - mean;
      sq_diff_sum += diff * diff;
    }
    const double stddev = std::sqrt(sq_diff_sum / static_cast<double>(period));
    const double upper = mean + num_std_dev * stddev;
    const double lower = mean - num_std_dev * stddev;
    const double bandwidth = (std::abs(mean) > 1e-12) ? ((upper - lower) / mean) : 0.0;
    const double range = upper - lower;
    const double percent_b = (range > 1e-12) ? ((prices[i] - lower) / range) : 0.5;

    out[i] = BollingerPoint{mean, upper, lower, bandwidth, percent_b, true};
  }
  return out;
}

} // namespace tickr::indicators

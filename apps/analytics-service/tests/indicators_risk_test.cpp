#include "indicators/technical_indicators.hpp"
#include "risk/risk_metrics.hpp"

#include <gtest/gtest.h>
#include <stdexcept>
#include <vector>

namespace {

TEST(IndicatorsTest, SmaEmaRsiMacdBollingerNumericalAccuracy) {
  const std::vector<double> prices{
      100.0, 102.0, 101.0, 104.0, 106.0, 105.0, 108.0, 110.0, 109.0, 112.0,
      115.0, 114.0, 116.0, 118.0, 120.0, 119.0, 121.0, 123.0, 122.0, 125.0,
      127.0, 126.0, 129.0, 131.0, 130.0, 133.0, 135.0, 134.0, 136.0, 138.0,
      140.0, 139.0, 142.0, 144.0, 143.0, 146.0};

  const auto sma = tickr::indicators::compute_sma(prices, 3);
  ASSERT_EQ(sma.size(), prices.size());
  EXPECT_FALSE(sma[0].valid);
  EXPECT_FALSE(sma[1].valid);
  EXPECT_TRUE(sma[2].valid);
  EXPECT_NEAR(sma[2].value, 101.0, 1e-9);
  EXPECT_NEAR(sma[3].value, 102.3333333333, 1e-6);

  const auto ema = tickr::indicators::compute_ema(prices, 3);
  ASSERT_EQ(ema.size(), prices.size());
  EXPECT_TRUE(ema[2].valid);
  EXPECT_NEAR(ema[2].value, 101.0, 1e-9);
  // EMA[3] = (104 - 101) * 0.5 + 101 = 102.5
  EXPECT_NEAR(ema[3].value, 102.5, 1e-9);

  const auto rsi = tickr::indicators::compute_rsi(prices, 14);
  ASSERT_EQ(rsi.size(), prices.size());
  EXPECT_FALSE(rsi[13].valid);
  EXPECT_TRUE(rsi[14].valid);
  EXPECT_GT(rsi.back().value, 50.0);
  EXPECT_LE(rsi.back().value, 100.0);

  const auto macd = tickr::indicators::compute_macd(prices, 12, 26, 9);
  ASSERT_EQ(macd.size(), prices.size());
  EXPECT_FALSE(macd[32].valid);
  EXPECT_TRUE(macd[33].valid);
  EXPECT_GT(macd.back().macd_line, 0.0);

  const auto bb = tickr::indicators::compute_bollinger_bands(prices, 20, 2.0);
  ASSERT_EQ(bb.size(), prices.size());
  EXPECT_TRUE(bb[19].valid);
  EXPECT_GT(bb.back().upper, bb.back().middle);
  EXPECT_LT(bb.back().lower, bb.back().middle);
}

TEST(IndicatorsTest, BoundaryConditionsAndValidation) {
  const std::vector<double> tiny{100.0, 101.0};
  EXPECT_FALSE(tickr::indicators::compute_sma(tiny, 5)[0].valid);
  EXPECT_FALSE(tickr::indicators::compute_ema({}, 5).size() > 0);
  EXPECT_THROW((void)tickr::indicators::compute_sma(tiny, 0), std::invalid_argument);
  EXPECT_THROW((void)tickr::indicators::compute_macd(tiny, 26, 12, 9), std::invalid_argument);
  EXPECT_THROW((void)tickr::indicators::compute_bollinger_bands(tiny, 2, -1.0), std::invalid_argument);

  const std::vector<double> flat{100.0, 100.0, 100.0, 100.0, 100.0};
  const auto rsi_flat = tickr::indicators::compute_rsi(flat, 3);
  EXPECT_NEAR(rsi_flat.back().value, 50.0, 1e-9);
}

TEST(RiskMetricsTest, ReturnsDrawdownSharpeSortinoVaRCorrelationAndRegime) {
  const std::vector<double> eq{100.0, 110.0, 99.0, 120.0};
  EXPECT_NEAR(tickr::risk::compute_total_return_pct(eq), 20.0, 1e-9);
  EXPECT_NEAR(tickr::risk::compute_max_drawdown_pct(eq), 10.0, 1e-9);

  const std::vector<double> rets{0.02, -0.01, 0.03, -0.02, 0.015, 0.01};
  const auto perf = tickr::risk::evaluate_performance(eq, rets, 0.0, 252.0);
  EXPECT_GT(perf.sharpe_ratio, 0.0);
  EXPECT_GT(perf.sortino_ratio, 0.0);
  EXPECT_GT(perf.annualized_volatility_pct, 0.0);
  EXPECT_NEAR(perf.value_at_risk_95_pct, 2.0, 1e-9);

  const std::vector<double> a{1.0, 2.0, 3.0, 4.0};
  const std::vector<double> b{2.0, 4.0, 6.0, 8.0};
  const std::vector<double> c{8.0, 6.0, 4.0, 2.0};
  EXPECT_NEAR(tickr::risk::compute_correlation(a, b), 1.0, 1e-9);
  EXPECT_NEAR(tickr::risk::compute_correlation(a, c), -1.0, 1e-9);
  const std::vector<double> mismatch{1.0, 2.0};
  EXPECT_THROW((void)tickr::risk::compute_correlation(a, mismatch), std::invalid_argument);

  const std::vector<double> crash{100.0, 95.0, 88.0, 80.0, 72.0};
  const auto reg = tickr::risk::analyze_trend_and_regime(crash, 252.0);
  EXPECT_EQ(reg.trend, "DOWNTREND");
  EXPECT_EQ(reg.regime, "MARKET_CRASH");

  const std::vector<double> v_px{100.0, 110.0};
  const std::vector<std::int64_t> v_qty{100, 300};
  const auto vol = tickr::risk::analyze_volume(v_px, v_qty);
  EXPECT_EQ(vol.total_volume, 400);
  EXPECT_NEAR(vol.vwap, 107.5, 1e-9);
}

} // namespace

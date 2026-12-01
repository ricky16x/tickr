#include "backtesting/backtest_engine.hpp"

#include <gtest/gtest.h>
#include <stdexcept>
#include <vector>

namespace {

std::vector<tickr::market::Candle> build_wave_candles() {
  // Downtrend followed by strong uptrend so MA crossover enters cleanly and captures upside.
  const std::vector<double> px{
      110.0, 108.0, 106.0, 104.0, 102.0, 100.0, 99.0, 101.0, 104.0, 108.0,
      113.0, 118.0, 123.0, 128.0, 132.0, 136.0, 133.0, 129.0, 125.0, 122.0};
  std::vector<tickr::market::Candle> out;
  out.reserve(px.size());
  for (std::size_t i = 0; i < px.size(); ++i) {
    out.push_back(tickr::market::Candle{
        "2026-12-01T00:0" + std::to_string(i) + ":00Z",
        px[i],
        px[i] + 1.0,
        px[i] - 1.0,
        px[i],
        1000,
    });
  }
  return out;
}

TEST(BacktestEngineTest, MovingAverageCrossoverSimulatesTradesAndComparison) {
  const auto candles = build_wave_candles();
  tickr::backtesting::BacktestEngine engine;

  tickr::backtesting::StrategyConfig sma_cfg;
  sma_cfg.strategy_id = "sma_3_6";
  sma_cfg.strategy_type = "MA_CROSSOVER";
  sma_cfg.fast_period = 3;
  sma_cfg.slow_period = 6;
  sma_cfg.initial_capital = 100000.0;
  sma_cfg.fee_bps = 5.0;
  sma_cfg.slippage_bps = 5.0;

  const auto res_sma = engine.run("run-sma", "user-1", "NSE-SIM", "RELIANCE", candles, sma_cfg);
  EXPECT_EQ(res_sma.equity_curve.size(), candles.size());
  EXPECT_GE(res_sma.trades.size(), 1U);
  EXPECT_GT(res_sma.final_equity, 100000.0);
  EXPECT_GT(res_sma.metrics.total_return_pct, 0.0);

  auto ema_cfg = sma_cfg;
  ema_cfg.strategy_id = "ema_3_6";
  ema_cfg.use_ema = true;
  const auto res_ema = engine.run("run-ema", "user-1", "NSE-SIM", "RELIANCE", candles, ema_cfg);
  EXPECT_EQ(res_ema.equity_curve.size(), candles.size());

  const auto cmp = tickr::backtesting::compare_backtest_runs("cmp-1", "user-1", {res_sma, res_ema});
  ASSERT_EQ(cmp.ranked_entries.size(), 2U);
  EXPECT_EQ(cmp.ranked_entries[0].rank_by_sharpe, 1U);
  EXPECT_EQ(cmp.best_run_id, cmp.ranked_entries[0].run_id);
}

TEST(BacktestEngineTest, RsiStrategyAndInvalidConfigValidation) {
  const auto candles = build_wave_candles();
  tickr::backtesting::BacktestEngine engine;

  tickr::backtesting::StrategyConfig rsi_cfg;
  rsi_cfg.strategy_id = "rsi_5";
  rsi_cfg.strategy_type = "RSI_MEAN_REVERSION";
  rsi_cfg.rsi_period = 5;
  rsi_cfg.rsi_oversold = 35.0;
  rsi_cfg.rsi_overbought = 75.0;
  rsi_cfg.stop_loss_pct = 5.0;

  const auto res = engine.run("run-rsi", "user-1", "NSE-SIM", "RELIANCE", candles, rsi_cfg);
  EXPECT_EQ(res.equity_curve.size(), candles.size());

  auto bad_cfg = rsi_cfg;
  bad_cfg.initial_capital = -500.0;
  EXPECT_THROW((void)engine.run("bad", "u", "NSE-SIM", "RELIANCE", candles, bad_cfg), std::invalid_argument);
}

} // namespace

#pragma once

#include "market/types.hpp"
#include "risk/risk_metrics.hpp"

#include <cstddef>
#include <string>
#include <vector>

namespace tickr::backtesting {

struct StrategyConfig {
  std::string strategy_id{"ma_crossover_default"};
  std::string strategy_type{"MA_CROSSOVER"}; // MA_CROSSOVER | RSI_MEAN_REVERSION
  std::size_t fast_period{10};
  std::size_t slow_period{25};
  bool use_ema{false};
  std::size_t rsi_period{14};
  double rsi_oversold{30.0};
  double rsi_overbought{70.0};
  double initial_capital{100000.0};
  double position_size_pct{95.0};
  double fee_bps{5.0};
  double slippage_bps{5.0};
  double stop_loss_pct{0.0};    // 0 = disabled
  double take_profit_pct{0.0};  // 0 = disabled
};

struct BacktestTrade {
  std::size_t entry_index{0};
  std::size_t exit_index{0};
  std::string entry_time;
  std::string exit_time;
  std::string side{"LONG"};
  double quantity{0.0};
  double entry_price{0.0};
  double exit_price{0.0};
  double fees_paid{0.0};
  double pnl{0.0};
  double return_pct{0.0};
  std::string exit_reason{"SIGNAL"};
};

struct EquityPoint {
  std::string timestamp;
  double equity{0.0};
  double cash{0.0};
  double position_value{0.0};
  double drawdown_pct{0.0};
};

struct BacktestResult {
  std::string run_id;
  std::string owner_id;
  std::string strategy_id;
  std::string exchange_id;
  std::string symbol;
  StrategyConfig config;
  std::vector<BacktestTrade> trades;
  std::vector<EquityPoint> equity_curve;
  std::vector<double> periodic_returns;
  tickr::risk::PerformanceMetrics metrics;
  std::size_t winning_trades{0};
  std::size_t losing_trades{0};
  double win_rate_pct{0.0};
  double profit_factor{0.0};
  double final_equity{0.0};
};

struct ComparisonEntry {
  std::string run_id;
  std::string strategy_id;
  std::string symbol;
  double total_return_pct{0.0};
  double sharpe_ratio{0.0};
  double max_drawdown_pct{0.0};
  double win_rate_pct{0.0};
  std::size_t rank_by_sharpe{0};
};

struct StrategyComparison {
  std::string comparison_id;
  std::string owner_id;
  std::vector<std::string> run_ids;
  std::vector<ComparisonEntry> ranked_entries;
  std::string best_run_id;
};

class BacktestEngine {
 public:
  [[nodiscard]] static BacktestResult run(
      const std::string& run_id,
      const std::string& owner_id,
      const std::string& exchange_id,
      const std::string& symbol,
      const std::vector<tickr::market::Candle>& candles,
      const StrategyConfig& cfg,
      double periods_per_year = 252.0);
};

[[nodiscard]] StrategyComparison compare_backtest_runs(
    const std::string& comparison_id,
    const std::string& owner_id,
    const std::vector<BacktestResult>& runs);

} // namespace tickr::backtesting

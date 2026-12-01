#include "backtesting/backtest_engine.hpp"
#include "indicators/technical_indicators.hpp"

#include <algorithm>
#include <cmath>
#include <stdexcept>

namespace tickr::backtesting {

namespace {

void validate_config(const StrategyConfig& cfg) {
  if (cfg.initial_capital <= 0.0) {
    throw std::invalid_argument("initial_capital must be positive");
  }
  if (cfg.position_size_pct <= 0.0 || cfg.position_size_pct > 100.0) {
    throw std::invalid_argument("position_size_pct must be in (0, 100]");
  }
  if (cfg.fee_bps < 0.0 || cfg.slippage_bps < 0.0) {
    throw std::invalid_argument("fee_bps and slippage_bps must be non-negative");
  }
  if (cfg.strategy_type == "MA_CROSSOVER") {
    if (cfg.fast_period == 0 || cfg.slow_period == 0 || cfg.fast_period >= cfg.slow_period) {
      throw std::invalid_argument("MA_CROSSOVER requires 0 < fast_period < slow_period");
    }
  } else if (cfg.strategy_type == "RSI_MEAN_REVERSION") {
    if (cfg.rsi_period == 0 || cfg.rsi_oversold <= 0.0 || cfg.rsi_overbought >= 100.0 || cfg.rsi_oversold >= cfg.rsi_overbought) {
      throw std::invalid_argument("RSI_MEAN_REVERSION requires 0 < rsi_oversold < rsi_overbought < 100");
    }
  } else {
    throw std::invalid_argument("unsupported strategy_type: " + cfg.strategy_type);
  }
}

} // namespace

BacktestResult BacktestEngine::run(
    const std::string& run_id,
    const std::string& owner_id,
    const std::string& exchange_id,
    const std::string& symbol,
    const std::vector<tickr::market::Candle>& candles,
    const StrategyConfig& cfg,
    double periods_per_year) const {
  validate_config(cfg);
  if (candles.size() < 2) {
    throw std::invalid_argument("at least 2 candles are required to execute a backtest");
  }

  std::vector<double> closes;
  closes.reserve(candles.size());
  for (const auto& c : candles) {
    if (c.close <= 0.0) {
      throw std::invalid_argument("candle close prices must be positive");
    }
    closes.push_back(c.close);
  }

  std::vector<tickr::indicators::SeriesValue> fast_line;
  std::vector<tickr::indicators::SeriesValue> slow_line;
  std::vector<tickr::indicators::SeriesValue> rsi_line;

  if (cfg.strategy_type == "MA_CROSSOVER") {
    if (cfg.use_ema) {
      fast_line = tickr::indicators::compute_ema(closes, cfg.fast_period);
      slow_line = tickr::indicators::compute_ema(closes, cfg.slow_period);
    } else {
      fast_line = tickr::indicators::compute_sma(closes, cfg.fast_period);
      slow_line = tickr::indicators::compute_sma(closes, cfg.slow_period);
    }
  } else {
    rsi_line = tickr::indicators::compute_rsi(closes, cfg.rsi_period);
  }

  BacktestResult result;
  result.run_id = run_id;
  result.owner_id = owner_id;
  result.strategy_id = cfg.strategy_id;
  result.exchange_id = exchange_id;
  result.symbol = symbol;
  result.config = cfg;

  double cash = cfg.initial_capital;
  bool in_position = false;
  double pos_qty = 0.0;
  double entry_price = 0.0;
  double entry_fee = 0.0;
  std::size_t entry_idx = 0;
  std::string entry_ts;

  const double fee_rate = cfg.fee_bps / 10000.0;
  const double slip_rate = cfg.slippage_bps / 10000.0;
  double peak_equity = cfg.initial_capital;

  result.equity_curve.reserve(candles.size());
  std::vector<double> raw_equities;
  raw_equities.reserve(candles.size());

  auto close_position = [&](std::size_t bar_idx, const std::string& reason) {
    const double exec_exit = closes[bar_idx] * (1.0 - slip_rate);
    const double gross_proceeds = pos_qty * exec_exit;
    const double exit_fee = gross_proceeds * fee_rate;
    cash += (gross_proceeds - exit_fee);

    const double net_cost = pos_qty * entry_price + entry_fee;
    const double net_proceeds = gross_proceeds - exit_fee;
    const double trade_pnl = net_proceeds - net_cost;
    const double ret_pct = (net_cost > 0.0) ? ((trade_pnl / net_cost) * 100.0) : 0.0;

    result.trades.push_back(BacktestTrade{
        entry_idx,
        bar_idx,
        entry_ts,
        candles[bar_idx].timestamp,
        "LONG",
        pos_qty,
        entry_price,
        exec_exit,
        entry_fee + exit_fee,
        trade_pnl,
        ret_pct,
        reason,
    });

    in_position = false;
    pos_qty = 0.0;
    entry_price = 0.0;
    entry_fee = 0.0;
  };

  for (std::size_t i = 0; i < candles.size(); ++i) {
    const double price = closes[i];

    if (in_position) {
      const double unrealized_pct = ((price - entry_price) / entry_price) * 100.0;
      if (cfg.stop_loss_pct > 0.0 && unrealized_pct <= -cfg.stop_loss_pct) {
        close_position(i, "STOP_LOSS");
      } else if (cfg.take_profit_pct > 0.0 && unrealized_pct >= cfg.take_profit_pct) {
        close_position(i, "TAKE_PROFIT");
      }
    }

    bool buy_signal = false;
    bool sell_signal = false;

    if (i > 0) {
      if (cfg.strategy_type == "MA_CROSSOVER") {
        if (fast_line[i].valid && slow_line[i].valid && fast_line[i - 1].valid && slow_line[i - 1].valid) {
          const bool crossed_up = (fast_line[i - 1].value <= slow_line[i - 1].value) && (fast_line[i].value > slow_line[i].value);
          const bool crossed_down = (fast_line[i - 1].value >= slow_line[i - 1].value) && (fast_line[i].value < slow_line[i].value);
          buy_signal = crossed_up;
          sell_signal = crossed_down;
        }
      } else {
        if (rsi_line[i].valid && rsi_line[i - 1].valid) {
          buy_signal = (rsi_line[i - 1].value <= cfg.rsi_oversold) && (rsi_line[i].value > cfg.rsi_oversold);
          sell_signal = rsi_line[i].value >= cfg.rsi_overbought;
        }
      }
    }

    if (!in_position && buy_signal) {
      const double exec_entry = price * (1.0 + slip_rate);
      const double deploy_cash = cash * (cfg.position_size_pct / 100.0);
      const double qty = std::floor(deploy_cash / (exec_entry * (1.0 + fee_rate)));
      if (qty >= 1.0) {
        const double notional = qty * exec_entry;
        const double fee = notional * fee_rate;
        if (notional + fee <= cash) {
          cash -= (notional + fee);
          in_position = true;
          pos_qty = qty;
          entry_price = exec_entry;
          entry_fee = fee;
          entry_idx = i;
          entry_ts = candles[i].timestamp;
        }
      }
    } else if (in_position && sell_signal) {
      close_position(i, "SIGNAL");
    }

    // Close any open position cleanly at the final bar so trades & realized stats stay balanced.
    if (in_position && i + 1 == candles.size()) {
      close_position(i, "END_OF_BACKTEST");
    }

    const double pos_val = in_position ? (pos_qty * price) : 0.0;
    const double eq = cash + pos_val;
    if (eq > peak_equity) {
      peak_equity = eq;
    }
    const double dd_pct = (peak_equity > 0.0) ? (((peak_equity - eq) / peak_equity) * 100.0) : 0.0;
    result.equity_curve.push_back(EquityPoint{candles[i].timestamp, eq, cash, pos_val, dd_pct});
    raw_equities.push_back(eq);
  }

  result.periodic_returns.reserve(raw_equities.size() - 1);
  for (std::size_t i = 1; i < raw_equities.size(); ++i) {
    if (raw_equities[i - 1] > 0.0) {
      result.periodic_returns.push_back((raw_equities[i] - raw_equities[i - 1]) / raw_equities[i - 1]);
    }
  }

  result.metrics = tickr::risk::evaluate_performance(raw_equities, result.periodic_returns, 0.0, periods_per_year);
  result.final_equity = raw_equities.back();

  double gross_wins = 0.0;
  double gross_losses = 0.0;
  for (const auto& t : result.trades) {
    if (t.pnl > 0.0) {
      result.winning_trades++;
      gross_wins += t.pnl;
    } else if (t.pnl < 0.0) {
      result.losing_trades++;
      gross_losses += (-t.pnl);
    }
  }
  if (!result.trades.empty()) {
    result.win_rate_pct = (static_cast<double>(result.winning_trades) / static_cast<double>(result.trades.size())) * 100.0;
  }
  if (gross_losses > 1e-12) {
    result.profit_factor = gross_wins / gross_losses;
  } else if (gross_wins > 0.0) {
    result.profit_factor = 999.0;
  }

  return result;
}

StrategyComparison compare_backtest_runs(
    const std::string& comparison_id,
    const std::string& owner_id,
    const std::vector<BacktestResult>& runs) {
  if (runs.size() < 2) {
    throw std::invalid_argument("strategy comparison requires at least 2 backtest runs");
  }

  StrategyComparison cmp;
  cmp.comparison_id = comparison_id;
  cmp.owner_id = owner_id;
  cmp.run_ids.reserve(runs.size());
  cmp.ranked_entries.reserve(runs.size());

  for (const auto& r : runs) {
    cmp.run_ids.push_back(r.run_id);
    cmp.ranked_entries.push_back(ComparisonEntry{
        r.run_id,
        r.strategy_id,
        r.symbol,
        r.metrics.total_return_pct,
        r.metrics.sharpe_ratio,
        r.metrics.max_drawdown_pct,
        r.win_rate_pct,
        0,
    });
  }

  std::sort(cmp.ranked_entries.begin(), cmp.ranked_entries.end(), [](const ComparisonEntry& a, const ComparisonEntry& b) {
    if (std::abs(a.sharpe_ratio - b.sharpe_ratio) > 1e-9) {
      return a.sharpe_ratio > b.sharpe_ratio;
    }
    return a.total_return_pct > b.total_return_pct;
  });

  for (std::size_t i = 0; i < cmp.ranked_entries.size(); ++i) {
    cmp.ranked_entries[i].rank_by_sharpe = i + 1;
  }
  cmp.best_run_id = cmp.ranked_entries.front().run_id;
  return cmp;
}

} // namespace tickr::backtesting

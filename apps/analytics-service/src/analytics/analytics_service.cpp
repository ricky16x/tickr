#include "analytics/analytics_service.hpp"

#include "indicators/technical_indicators.hpp"
#include "risk/risk_metrics.hpp"

#include <algorithm>
#include <cctype>
#include <chrono>
#include <cmath>
#include <cstdint>
#include <iterator>
#include <limits>
#include <openssl/rand.h>
#include <set>
#include <vector>

namespace tickr::analytics {

namespace {

std::string generate_id(const std::string& prefix) {
  std::uint8_t bytes[12]{};
  if (RAND_bytes(bytes, sizeof(bytes)) != 1) {
    const auto now = std::chrono::steady_clock::now().time_since_epoch().count();
    return prefix + "-" + std::to_string(now);
  }
  static constexpr char kHex[] = "0123456789abcdef";
  std::string out = prefix + "-";
  out.reserve(out.size() + sizeof(bytes) * 2);
  for (std::uint8_t b : bytes) {
    out.push_back(kHex[(b >> 4) & 0x0F]);
    out.push_back(kHex[b & 0x0F]);
  }
  return out;
}

class ScopedDurationRecorder {
 public:
  explicit ScopedDurationRecorder(std::atomic<std::uint64_t>& target) noexcept
      : target_(target), start_(std::chrono::steady_clock::now()) {}
  ~ScopedDurationRecorder() {
    const auto us = std::chrono::duration_cast<std::chrono::microseconds>(
                        std::chrono::steady_clock::now() - start_)
                        .count();
    if (us > 0) {
      target_.fetch_add(static_cast<std::uint64_t>(us), std::memory_order_relaxed);
    }
  }

 private:
  std::atomic<std::uint64_t>& target_;
  std::chrono::steady_clock::time_point start_;
};

std::size_t parse_size_or(const Json::Value& v, const char* key, std::size_t def_val) {
  if (!v.isMember(key) || v[key].isNull()) {
    return def_val;
  }
  const auto& field = v[key];
  if (field.isBool() || !field.isIntegral()) {
    throw AnalyticsValidationError(std::string("field '") + key + "' must be a non-negative integer");
  }
  if (field.isInt64()) {
    const auto s = field.asInt64();
    if (s < 0) {
      throw AnalyticsValidationError(std::string("field '") + key + "' must be a non-negative integer");
    }
    return static_cast<std::size_t>(s);
  }
  const auto u = field.asUInt64();
  if (u > std::numeric_limits<std::size_t>::max()) {
    throw AnalyticsValidationError(std::string("field '") + key + "' overflows size limit");
  }
  return static_cast<std::size_t>(u);
}

double parse_double_or(const Json::Value& v, const char* key, double def_val) {
  if (!v.isMember(key) || v[key].isNull()) {
    return def_val;
  }
  if (v[key].isBool() || !v[key].isNumeric()) {
    throw AnalyticsValidationError(std::string("field '") + key + "' must be numeric");
  }
  const double out = v[key].asDouble();
  if (!std::isfinite(out)) {
    throw AnalyticsValidationError(std::string("field '") + key + "' must be finite");
  }
  return out;
}

void validate_market_param(const std::string& val, const char* field, bool allow_symbol_punct) {
  if (val.empty() || val.size() > 64 || val.find("..") != std::string::npos) {
    throw AnalyticsValidationError(std::string("invalid '") + field + "' parameter");
  }
  for (char raw : val) {
    const auto ch = static_cast<unsigned char>(raw);
    const bool ok = std::isalnum(ch) != 0 || (allow_symbol_punct && (ch == '.' || ch == '_' || ch == ':' || ch == '-'));
    if (!ok) {
      throw AnalyticsValidationError(std::string("field '") + field + "' contains invalid characters");
    }
  }
}

// Bars per trading year for a candle interval, on the 252-day / 6.5-hour year market-engine simulates.
// Without an interval the series is assumed to be daily.
double default_periods_per_year(const Json::Value& req) {
  constexpr double kDays = 252.0;
  constexpr double kMinutes = kDays * 6.5 * 60.0;
  const bool uses_candles = req.isMember("symbol") && !req.isMember("prices") && !req.isMember("equity_curve") &&
                            !req.isMember("periodic_returns");
  if (!req.isMember("interval")) {
    // resolve_candles fetches 1m bars when the caller names a symbol but no interval.
    return uses_candles && !req.isMember("candles") ? kMinutes : kDays;
  }
  const std::string interval = req["interval"].isString() ? req["interval"].asString() : "";
  if (interval == "1m") return kMinutes;
  if (interval == "5m") return kMinutes / 5.0;
  if (interval == "15m") return kMinutes / 15.0;
  if (interval == "30m") return kMinutes / 30.0;
  if (interval == "1h") return kMinutes / 60.0;
  return kDays;
}

tickr::backtesting::StrategyConfig parse_strategy_config(const Json::Value& req) {
  tickr::backtesting::StrategyConfig cfg;
  if (req.isMember("strategy_id") && req["strategy_id"].isString() && !req["strategy_id"].asString().empty()) {
    cfg.strategy_id = req["strategy_id"].asString();
  }
  if (req.isMember("strategy_type") && req["strategy_type"].isString() && !req["strategy_type"].asString().empty()) {
    cfg.strategy_type = req["strategy_type"].asString();
  }
  cfg.fast_period = parse_size_or(req, "fast_period", cfg.fast_period);
  cfg.slow_period = parse_size_or(req, "slow_period", cfg.slow_period);
  if (req.isMember("use_ema") && req["use_ema"].isBool()) {
    cfg.use_ema = req["use_ema"].asBool();
  }
  cfg.rsi_period = parse_size_or(req, "rsi_period", cfg.rsi_period);
  cfg.rsi_oversold = parse_double_or(req, "rsi_oversold", cfg.rsi_oversold);
  cfg.rsi_overbought = parse_double_or(req, "rsi_overbought", cfg.rsi_overbought);
  cfg.initial_capital = parse_double_or(req, "initial_capital", cfg.initial_capital);
  cfg.position_size_pct = parse_double_or(req, "position_size_pct", cfg.position_size_pct);
  cfg.fee_bps = parse_double_or(req, "fee_bps", cfg.fee_bps);
  cfg.slippage_bps = parse_double_or(req, "slippage_bps", cfg.slippage_bps);
  cfg.stop_loss_pct = parse_double_or(req, "stop_loss_pct", cfg.stop_loss_pct);
  cfg.take_profit_pct = parse_double_or(req, "take_profit_pct", cfg.take_profit_pct);
  return cfg;
}

Json::Value series_to_json(const std::vector<tickr::indicators::SeriesValue>& values) {
  Json::Value arr(Json::arrayValue);
  for (const auto& pt : values) {
    Json::Value item(Json::objectValue);
    item["valid"] = pt.valid;
    item["value"] = pt.valid ? Json::Value(pt.value) : Json::Value(Json::nullValue);
    arr.append(item);
  }
  return arr;
}

Json::Value docs_to_json_array(const std::vector<Json::Value>& docs) {
  Json::Value arr(Json::arrayValue);
  for (const auto& d : docs) {
    arr.append(d);
  }
  return arr;
}

void require_owner(const std::string& owner_id) {
  if (owner_id.empty()) {
    throw AnalyticsValidationError("missing verified user identity (X-Verified-User-ID)");
  }
}

std::vector<double> parse_double_array(const Json::Value& arr, const char* name) {
  if (!arr.isArray()) {
    throw AnalyticsValidationError(std::string("field '") + name + "' must be a JSON array");
  }
  std::vector<double> out;
  out.reserve(arr.size());
  for (const auto& v : arr) {
    if (!v.isNumeric()) {
      throw AnalyticsValidationError(std::string("all elements of '") + name + "' must be numeric");
    }
    out.push_back(v.asDouble());
  }
  return out;
}

} // namespace

AnalyticsCoordinator::AnalyticsCoordinator(
    tickr::persistence::AnalyticsRepository& repo,
    tickr::market::MarketDataSource& market_data)
    : repo_(repo), market_data_(market_data) {}

bool AnalyticsCoordinator::check_ready() {
  return repo_.ping();
}

std::vector<tickr::market::Candle> AnalyticsCoordinator::resolve_candles(const Json::Value& req) const {
  if (req.isMember("candles") && !req["candles"].isNull()) {
    const auto& arr = req["candles"];
    if (!arr.isArray() || arr.empty()) {
      throw AnalyticsValidationError("field 'candles' must be a non-empty array");
    }
    std::vector<tickr::market::Candle> out;
    out.reserve(arr.size());
    for (Json::ArrayIndex i = 0; i < arr.size(); ++i) {
      const auto& c = arr[i];
      if (!c.isObject() || !c.isMember("close") || !c["close"].isNumeric()) {
        throw AnalyticsValidationError("each candle requires numeric 'close'");
      }
      tickr::market::Candle item;
      item.timestamp = c.get("timestamp", c.get("open_time", std::to_string(i))).asString();
      item.close = c["close"].asDouble();
      item.open = c.isMember("open") && c["open"].isNumeric() ? c["open"].asDouble() : item.close;
      item.high = c.isMember("high") && c["high"].isNumeric() ? c["high"].asDouble() : std::max(item.open, item.close);
      item.low = c.isMember("low") && c["low"].isNumeric() ? c["low"].asDouble() : std::min(item.open, item.close);
      item.volume = c.isMember("volume") && c["volume"].isNumeric() ? c["volume"].asInt64() : 0;
      out.push_back(std::move(item));
    }
    return out;
  }

  const std::string symbol = req.get("symbol", "").asString();
  if (symbol.empty()) {
    throw AnalyticsValidationError("either 'candles' or 'symbol' must be provided");
  }
  validate_market_param(symbol, "symbol", true);
  const std::string interval = req.get("interval", "1m").asString();
  validate_market_param(interval, "interval", false);
  const std::size_t raw_limit = parse_size_or(req, "limit", 250);
  if (raw_limit == 0 || raw_limit > 5000) {
    throw AnalyticsValidationError("'limit' must be between 1 and 5000");
  }
  return market_data_.fetch_candles(symbol, interval, static_cast<std::int32_t>(raw_limit));
}

std::vector<double> AnalyticsCoordinator::resolve_prices(const Json::Value& req) const {
  if (req.isMember("prices") && !req["prices"].isNull()) {
    auto prices = parse_double_array(req["prices"], "prices");
    if (prices.empty()) {
      throw AnalyticsValidationError("'prices' cannot be empty");
    }
    return prices;
  }
  const auto candles = resolve_candles(req);
  if (candles.empty()) {
    throw AnalyticsValidationError("no candles returned by market data source");
  }
  std::vector<double> closes;
  closes.reserve(candles.size());
  std::transform(candles.begin(), candles.end(), std::back_inserter(closes),
                 [](const auto& c) { return c.close; });
  return closes;
}

Json::Value AnalyticsCoordinator::compute_indicators(const Json::Value& req) {
  ScopedDurationRecorder timer(compute_duration_us_total_);
  indicator_calls_.fetch_add(1, std::memory_order_relaxed);

  const auto prices = resolve_prices(req);
  std::set<std::string> requested;
  if (req.isMember("indicators") && req["indicators"].isArray() && !req["indicators"].empty()) {
    for (const auto& item : req["indicators"]) {
      requested.insert(item.asString());
    }
  } else {
    requested = {"SMA", "EMA", "RSI", "MACD", "BOLLINGER"};
  }

  const std::size_t sma_period = parse_size_or(req, "sma_period", 20);
  const std::size_t ema_period = parse_size_or(req, "ema_period", 20);
  const std::size_t rsi_period = parse_size_or(req, "rsi_period", 14);
  const std::size_t macd_fast = parse_size_or(req, "macd_fast", 12);
  const std::size_t macd_slow = parse_size_or(req, "macd_slow", 26);
  const std::size_t macd_signal = parse_size_or(req, "macd_signal", 9);
  const std::size_t bb_period = parse_size_or(req, "bb_period", 20);
  const double bb_std = parse_double_or(req, "bb_std_dev", 2.0);

  Json::Value out(Json::objectValue);
  out["count"] = static_cast<Json::UInt64>(prices.size());
  if (req.isMember("symbol") && req["symbol"].isString()) {
    out["symbol"] = req["symbol"].asString();
  }

  try {
    if (requested.contains("SMA")) {
      out["sma"] = series_to_json(tickr::indicators::compute_sma(prices, sma_period));
    }
    if (requested.contains("EMA")) {
      out["ema"] = series_to_json(tickr::indicators::compute_ema(prices, ema_period));
    }
    if (requested.contains("RSI")) {
      out["rsi"] = series_to_json(tickr::indicators::compute_rsi(prices, rsi_period));
    }
    if (requested.contains("MACD")) {
      const auto macd = tickr::indicators::compute_macd(prices, macd_fast, macd_slow, macd_signal);
      Json::Value arr(Json::arrayValue);
      for (const auto& m : macd) {
        Json::Value item(Json::objectValue);
        item["valid"] = m.valid;
        item["macd_line"] = m.valid ? Json::Value(m.macd_line) : Json::Value(Json::nullValue);
        item["signal_line"] = m.valid ? Json::Value(m.signal_line) : Json::Value(Json::nullValue);
        item["histogram"] = m.valid ? Json::Value(m.histogram) : Json::Value(Json::nullValue);
        arr.append(item);
      }
      out["macd"] = arr;
    }
    if (requested.contains("BOLLINGER")) {
      const auto bb = tickr::indicators::compute_bollinger_bands(prices, bb_period, bb_std);
      Json::Value arr(Json::arrayValue);
      for (const auto& b : bb) {
        Json::Value item(Json::objectValue);
        item["valid"] = b.valid;
        item["middle"] = b.valid ? Json::Value(b.middle) : Json::Value(Json::nullValue);
        item["upper"] = b.valid ? Json::Value(b.upper) : Json::Value(Json::nullValue);
        item["lower"] = b.valid ? Json::Value(b.lower) : Json::Value(Json::nullValue);
        item["bandwidth"] = b.valid ? Json::Value(b.bandwidth) : Json::Value(Json::nullValue);
        item["percent_b"] = b.valid ? Json::Value(b.percent_b) : Json::Value(Json::nullValue);
        arr.append(item);
      }
      out["bollinger"] = arr;
    }
  } catch (const std::invalid_argument& ex) {
    throw AnalyticsValidationError(ex.what());
  }
  return out;
}

Json::Value AnalyticsCoordinator::compute_risk_metrics(const Json::Value& req) {
  ScopedDurationRecorder timer(compute_duration_us_total_);
  risk_calls_.fetch_add(1, std::memory_order_relaxed);

  std::vector<double> equity;
  std::vector<double> returns;
  std::vector<double> prices;
  std::vector<std::int64_t> volumes;

  if (req.isMember("equity_curve") && !req["equity_curve"].isNull()) {
    equity = parse_double_array(req["equity_curve"], "equity_curve");
  }
  if (req.isMember("periodic_returns") && !req["periodic_returns"].isNull()) {
    returns = parse_double_array(req["periodic_returns"], "periodic_returns");
  }
  if (equity.empty() && returns.empty()) {
    if (req.isMember("prices") && !req["prices"].isNull()) {
      prices = parse_double_array(req["prices"], "prices");
    } else {
      const auto candles = resolve_candles(req);
      prices.reserve(candles.size());
      volumes.reserve(candles.size());
      for (const auto& c : candles) {
        prices.push_back(c.close);
        volumes.push_back(c.volume);
      }
    }
    if (prices.size() < 2) {
      throw AnalyticsValidationError("at least 2 data points required for risk metrics");
    }
    if (prices.front() <= 0.0) {
      throw AnalyticsValidationError("initial price must be positive");
    }
    const double initial_px = prices.front();
    equity.reserve(prices.size());
    std::transform(prices.begin(), prices.end(), std::back_inserter(equity),
                   [initial_px](double p) { return 100.0 * (p / initial_px); });
  }
  if (returns.empty() && equity.size() >= 2) {
    returns.reserve(equity.size() - 1);
    for (std::size_t i = 1; i < equity.size(); ++i) {
      returns.push_back(equity[i - 1] > 0.0 ? (equity[i] - equity[i - 1]) / equity[i - 1] : 0.0);
    }
  }
  if (equity.empty() && !returns.empty()) {
    double cur = 100.0;
    equity.push_back(cur);
    for (double r : returns) {
      cur *= (1.0 + r);
      equity.push_back(cur);
    }
  }
  if (equity.size() < 2 || returns.empty()) {
    throw AnalyticsValidationError("insufficient data points to evaluate risk metrics");
  }

  const double risk_free = parse_double_or(req, "risk_free_rate_annual", 0.0);
  const double periods_per_year = parse_double_or(req, "periods_per_year", default_periods_per_year(req));
  const double confidence = parse_double_or(req, "confidence_level", 0.95);

  try {
    const auto pm = tickr::risk::evaluate_performance(equity, returns, risk_free, periods_per_year);
    const double var_pct = tickr::risk::compute_historical_var_pct(returns, confidence);

    Json::Value out(Json::objectValue);
    out["total_return_pct"] = pm.total_return_pct;
    out["annualized_return_pct"] = pm.annualized_return_pct;
    out["annualized_volatility_pct"] = pm.annualized_volatility_pct;
    out["sharpe_ratio"] = pm.sharpe_ratio;
    out["sortino_ratio"] = pm.sortino_ratio;
    out["max_drawdown_pct"] = pm.max_drawdown_pct;
    out["value_at_risk_pct"] = var_pct;
    out["confidence_level"] = confidence;
    out["observations"] = static_cast<Json::UInt64>(returns.size());

    if (req.isMember("benchmark_returns") && !req["benchmark_returns"].isNull()) {
      const auto bench = parse_double_array(req["benchmark_returns"], "benchmark_returns");
      out["correlation_vs_benchmark"] = tickr::risk::compute_correlation(returns, bench);
    }
    if (!prices.empty() && volumes.size() == prices.size()) {
      const auto vs = tickr::risk::analyze_volume(prices, volumes);
      Json::Value vol_json(Json::objectValue);
      vol_json["total_volume"] = static_cast<Json::Int64>(vs.total_volume);
      vol_json["mean_volume"] = vs.mean_volume;
      vol_json["stddev_volume"] = vs.stddev_volume;
      vol_json["min_volume"] = static_cast<Json::Int64>(vs.min_volume);
      vol_json["max_volume"] = static_cast<Json::Int64>(vs.max_volume);
      vol_json["vwap"] = vs.vwap;
      out["volume_statistics"] = vol_json;
    }
    return out;
  } catch (const std::invalid_argument& ex) {
    throw AnalyticsValidationError(ex.what());
  }
}

Json::Value AnalyticsCoordinator::analyze_regime(const Json::Value& req) {
  ScopedDurationRecorder timer(compute_duration_us_total_);
  const auto prices = resolve_prices(req);
  if (prices.size() < 2) {
    throw AnalyticsValidationError("at least 2 prices required for regime analysis");
  }
  const double periods_per_year = parse_double_or(req, "periods_per_year", default_periods_per_year(req));
  const auto r = tickr::risk::analyze_trend_and_regime(prices, periods_per_year);

  Json::Value out(Json::objectValue);
  out["regime"] = r.regime;
  out["trend"] = r.trend;
  out["drift_annualized_pct"] = r.drift_annualized_pct;
  out["volatility_annualized_pct"] = r.volatility_annualized_pct;
  out["slope_per_bar"] = r.slope_per_bar;
  out["recent_drawdown_pct"] = r.recent_drawdown_pct;
  out["observations"] = static_cast<Json::UInt64>(prices.size());
  return out;
}

Json::Value AnalyticsCoordinator::create_strategy(const std::string& owner_id, const Json::Value& req) {
  require_owner(owner_id);
  const std::string name = req.get("name", "").asString();
  if (name.empty()) {
    throw AnalyticsValidationError("field 'name' is required");
  }

  tickr::persistence::StrategyDefinitionDoc doc;
  doc.owner_id = owner_id;
  doc.name = name;
  doc.description = req.get("description", "").asString();
  doc.config = parse_strategy_config(req);
  doc.strategy_type = doc.config.strategy_type;
  if (req.isMember("strategy_id") && req["strategy_id"].isString() && !req["strategy_id"].asString().empty()) {
    doc.strategy_id = req["strategy_id"].asString();
  } else {
    doc.strategy_id = generate_id("strat");
  }
  doc.config.strategy_id = doc.strategy_id;

  if (doc.strategy_type != "MA_CROSSOVER" && doc.strategy_type != "RSI_MEAN_REVERSION") {
    throw AnalyticsValidationError("unsupported strategy_type: " + doc.strategy_type);
  }
  if (doc.config.initial_capital <= 0.0 || doc.config.position_size_pct <= 0.0 || doc.config.position_size_pct > 100.0) {
    throw AnalyticsValidationError("invalid capital or position_size_pct in strategy definition");
  }

  repo_.save_strategy(doc);

  Json::Value out(Json::objectValue);
  out["strategy_id"] = doc.strategy_id;
  out["owner_id"] = doc.owner_id;
  out["name"] = doc.name;
  out["strategy_type"] = doc.strategy_type;
  out["description"] = doc.description;
  out["schema_version"] = doc.schema_version;
  return out;
}

Json::Value AnalyticsCoordinator::list_strategies(const std::string& owner_id, std::int32_t limit) {
  require_owner(owner_id);
  Json::Value out(Json::objectValue);
  out["strategies"] = docs_to_json_array(repo_.list_strategies(owner_id, limit));
  return out;
}

Json::Value AnalyticsCoordinator::run_backtest(const std::string& owner_id, const Json::Value& req) {
  ScopedDurationRecorder timer(compute_duration_us_total_);
  require_owner(owner_id);

  const std::string symbol = req.get("symbol", "").asString();
  if (symbol.empty()) {
    throw AnalyticsValidationError("field 'symbol' is required");
  }
  const std::string exchange_id = req.get("exchange_id", "NSE-SIM").asString();
  const auto candles = resolve_candles(req);
  if (candles.size() < 2) {
    throw AnalyticsValidationError("at least 2 candles required to run a backtest");
  }

  auto cfg = parse_strategy_config(req);
  const std::string run_id =
      (req.isMember("run_id") && req["run_id"].isString() && !req["run_id"].asString().empty())
          ? req["run_id"].asString()
          : generate_id("run");
  const double periods_per_year = parse_double_or(req, "periods_per_year", default_periods_per_year(req));

  tickr::backtesting::BacktestResult res;
  try {
    res = engine_.run(run_id, owner_id, exchange_id, symbol, candles, cfg, periods_per_year);
  } catch (const std::invalid_argument& ex) {
    throw AnalyticsValidationError(ex.what());
  }

  repo_.save_backtest_run(res, "COMPLETED");

  Json::Value report_summary(Json::objectValue);
  report_summary["run_id"] = res.run_id;
  report_summary["symbol"] = res.symbol;
  report_summary["strategy_id"] = res.strategy_id;
  report_summary["total_return_pct"] = res.metrics.total_return_pct;
  report_summary["sharpe_ratio"] = res.metrics.sharpe_ratio;
  report_summary["max_drawdown_pct"] = res.metrics.max_drawdown_pct;
  report_summary["total_trades"] = static_cast<Json::UInt64>(res.trades.size());

  tickr::persistence::AnalyticsReportDoc rpt;
  rpt.report_id = generate_id("rpt");
  rpt.owner_id = owner_id;
  rpt.report_type = "BACKTEST_SUMMARY";
  rpt.summary = report_summary;
  repo_.save_report(rpt);

  backtests_executed_.fetch_add(1, std::memory_order_relaxed);

  const auto saved = repo_.get_backtest_run(owner_id, res.run_id);
  if (saved.has_value()) {
    return *saved;
  }

  Json::Value fallback(Json::objectValue);
  fallback["run_id"] = res.run_id;
  fallback["owner_id"] = res.owner_id;
  fallback["strategy_id"] = res.strategy_id;
  fallback["exchange_id"] = res.exchange_id;
  fallback["symbol"] = res.symbol;
  fallback["status"] = "COMPLETED";
  return fallback;
}

Json::Value AnalyticsCoordinator::list_backtests(const std::string& owner_id, std::int32_t limit) {
  require_owner(owner_id);
  Json::Value out(Json::objectValue);
  out["backtests"] = docs_to_json_array(repo_.list_backtest_runs(owner_id, limit));
  return out;
}

Json::Value AnalyticsCoordinator::get_backtest(const std::string& owner_id, const std::string& run_id) {
  require_owner(owner_id);
  if (run_id.empty()) {
    throw AnalyticsValidationError("run_id is required");
  }
  const auto doc = repo_.get_backtest_run(owner_id, run_id);
  if (!doc.has_value()) {
    throw AnalyticsNotFoundError("backtest run not found");
  }
  return *doc;
}

Json::Value AnalyticsCoordinator::compare_strategies(const std::string& owner_id, const Json::Value& req) {
  ScopedDurationRecorder timer(compute_duration_us_total_);
  require_owner(owner_id);

  if (!req.isMember("run_ids") || !req["run_ids"].isArray() || req["run_ids"].size() < 2) {
    throw AnalyticsValidationError("field 'run_ids' requires at least 2 backtest run IDs");
  }

  std::vector<tickr::backtesting::BacktestResult> runs;
  runs.reserve(req["run_ids"].size());
  for (const auto& item : req["run_ids"]) {
    const std::string rid = item.asString();
    const auto doc_opt = repo_.get_backtest_run(owner_id, rid);
    if (!doc_opt.has_value()) {
      throw AnalyticsNotFoundError("backtest run not found for comparison: " + rid);
    }
    const auto& d = *doc_opt;
    tickr::backtesting::BacktestResult stub;
    stub.run_id = d.get("run_id", rid).asString();
    stub.owner_id = owner_id;
    stub.strategy_id = d.get("strategy_id", "").asString();
    stub.symbol = d.get("symbol", "").asString();
    const auto& m = d["metrics"];
    stub.metrics.total_return_pct = m.get("total_return_pct", 0.0).asDouble();
    stub.metrics.sharpe_ratio = m.get("sharpe_ratio", 0.0).asDouble();
    stub.metrics.max_drawdown_pct = m.get("max_drawdown_pct", 0.0).asDouble();
    stub.win_rate_pct = m.get("win_rate_pct", 0.0).asDouble();
    runs.push_back(std::move(stub));
  }

  const std::string cmp_id = generate_id("cmp");
  const auto cmp = tickr::backtesting::compare_backtest_runs(cmp_id, owner_id, runs);
  repo_.save_strategy_comparison(cmp);
  comparisons_executed_.fetch_add(1, std::memory_order_relaxed);

  Json::Value out(Json::objectValue);
  out["comparison_id"] = cmp.comparison_id;
  out["owner_id"] = cmp.owner_id;
  out["best_run_id"] = cmp.best_run_id;
  Json::Value ranked(Json::arrayValue);
  for (const auto& e : cmp.ranked_entries) {
    Json::Value item(Json::objectValue);
    item["run_id"] = e.run_id;
    item["strategy_id"] = e.strategy_id;
    item["symbol"] = e.symbol;
    item["total_return_pct"] = e.total_return_pct;
    item["sharpe_ratio"] = e.sharpe_ratio;
    item["max_drawdown_pct"] = e.max_drawdown_pct;
    item["win_rate_pct"] = e.win_rate_pct;
    item["rank_by_sharpe"] = static_cast<Json::UInt64>(e.rank_by_sharpe);
    ranked.append(item);
  }
  out["ranked_entries"] = ranked;
  return out;
}

Json::Value AnalyticsCoordinator::list_comparisons(const std::string& owner_id, std::int32_t limit) {
  require_owner(owner_id);
  Json::Value out(Json::objectValue);
  out["comparisons"] = docs_to_json_array(repo_.list_comparisons(owner_id, limit));
  return out;
}

Json::Value AnalyticsCoordinator::list_reports(const std::string& owner_id, std::int32_t limit) {
  require_owner(owner_id);
  Json::Value out(Json::objectValue);
  out["reports"] = docs_to_json_array(repo_.list_reports(owner_id, limit));
  return out;
}

Json::Value AnalyticsCoordinator::create_scenario(const std::string& owner_id, const Json::Value& req) {
  require_owner(owner_id);
  const std::string name = req.get("name", "").asString();
  const std::string regime = req.get("regime", "").asString();
  if (name.empty() || regime.empty()) {
    throw AnalyticsValidationError("fields 'name' and 'regime' are required");
  }

  tickr::persistence::SimulationScenarioDoc doc;
  doc.scenario_id =
      (req.isMember("scenario_id") && req["scenario_id"].isString() && !req["scenario_id"].asString().empty())
          ? req["scenario_id"].asString()
          : generate_id("scen");
  doc.owner_id = owner_id;
  doc.name = name;
  doc.regime = regime;
  doc.symbol = req.get("symbol", "").asString();
  doc.drift_annualized_pct = parse_double_or(req, "drift_annualized_pct", 0.0);
  doc.volatility_annualized_pct = parse_double_or(req, "volatility_annualized_pct", 20.0);
  doc.shock_pct = parse_double_or(req, "shock_pct", 0.0);
  doc.description = req.get("description", "").asString();

  repo_.save_scenario(doc);

  Json::Value out(Json::objectValue);
  out["scenario_id"] = doc.scenario_id;
  out["owner_id"] = doc.owner_id;
  out["name"] = doc.name;
  out["regime"] = doc.regime;
  out["symbol"] = doc.symbol;
  out["drift_annualized_pct"] = doc.drift_annualized_pct;
  out["volatility_annualized_pct"] = doc.volatility_annualized_pct;
  out["shock_pct"] = doc.shock_pct;
  out["description"] = doc.description;
  return out;
}

Json::Value AnalyticsCoordinator::list_scenarios(const std::string& owner_id, std::int32_t limit) {
  require_owner(owner_id);
  Json::Value out(Json::objectValue);
  out["scenarios"] = docs_to_json_array(repo_.list_scenarios(owner_id, limit));
  return out;
}

AnalyticsTelemetry AnalyticsCoordinator::telemetry() const noexcept {
  return AnalyticsTelemetry{
      backtests_executed_.load(std::memory_order_relaxed),
      indicator_calls_.load(std::memory_order_relaxed),
      risk_calls_.load(std::memory_order_relaxed),
      comparisons_executed_.load(std::memory_order_relaxed),
      compute_duration_us_total_.load(std::memory_order_relaxed),
  };
}

} // namespace tickr::analytics

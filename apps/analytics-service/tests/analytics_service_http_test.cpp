#include "analytics/analytics_service.hpp"
#include "indicators/technical_indicators.hpp"
#include "market/market_data_client.hpp"
#include "persistence/mongo_client.hpp"
#include "risk/risk_metrics.hpp"
#include "transport/http_server.hpp"

#include <arpa/inet.h>
#include <chrono>
#include <cmath>
#include <gtest/gtest.h>
#include <iostream>
#include <map>
#include <mutex>
#include <netinet/in.h>
#include <sstream>
#include <sys/socket.h>
#include <thread>
#include <unistd.h>
#include <vector>

namespace {

class InMemoryRepo final : public tickr::persistence::AnalyticsRepository {
 public:
  bool ready{true};
  std::mutex mu;
  std::vector<Json::Value> strategies;
  std::vector<Json::Value> backtests;
  std::vector<Json::Value> comparisons;
  std::vector<Json::Value> reports;
  std::vector<Json::Value> scenarios;

  bool ping() override { return ready; }

  void save_strategy(const tickr::persistence::StrategyDefinitionDoc& doc) override {
    std::lock_guard<std::mutex> lock(mu);
    Json::Value j(Json::objectValue);
    j["strategy_id"] = doc.strategy_id;
    j["owner_id"] = doc.owner_id;
    j["name"] = doc.name;
    j["strategy_type"] = doc.strategy_type;
    j["description"] = doc.description;
    j["schema_version"] = doc.schema_version;
    strategies.push_back(j);
  }

  std::vector<Json::Value> list_strategies(const std::string& owner_id, std::int32_t limit) override {
    std::lock_guard<std::mutex> lock(mu);
    std::vector<Json::Value> out;
    for (const auto& s : strategies) {
      if (s["owner_id"].asString() == owner_id && static_cast<std::int32_t>(out.size()) < limit) {
        out.push_back(s);
      }
    }
    return out;
  }

  void save_backtest_run(const tickr::backtesting::BacktestResult& res, const std::string& status) override {
    std::lock_guard<std::mutex> lock(mu);
    Json::Value m(Json::objectValue);
    m["total_return_pct"] = res.metrics.total_return_pct;
    m["annualized_return_pct"] = res.metrics.annualized_return_pct;
    m["annualized_volatility_pct"] = res.metrics.annualized_volatility_pct;
    m["sharpe_ratio"] = res.metrics.sharpe_ratio;
    m["sortino_ratio"] = res.metrics.sortino_ratio;
    m["max_drawdown_pct"] = res.metrics.max_drawdown_pct;
    m["value_at_risk_95_pct"] = res.metrics.value_at_risk_95_pct;
    m["win_rate_pct"] = res.win_rate_pct;
    m["profit_factor"] = res.profit_factor;
    m["total_trades"] = static_cast<Json::UInt64>(res.trades.size());
    m["final_equity"] = res.final_equity;

    Json::Value j(Json::objectValue);
    j["run_id"] = res.run_id;
    j["owner_id"] = res.owner_id;
    j["strategy_id"] = res.strategy_id;
    j["exchange_id"] = res.exchange_id;
    j["symbol"] = res.symbol;
    j["status"] = status;
    j["metrics"] = m;
    backtests.push_back(j);
  }

  std::optional<Json::Value> get_backtest_run(const std::string& owner_id, const std::string& run_id) override {
    std::lock_guard<std::mutex> lock(mu);
    for (const auto& b : backtests) {
      if (b["run_id"].asString() == run_id && b["owner_id"].asString() == owner_id) {
        return b;
      }
    }
    return std::nullopt;
  }

  std::vector<Json::Value> list_backtest_runs(const std::string& owner_id, std::int32_t limit) override {
    std::lock_guard<std::mutex> lock(mu);
    std::vector<Json::Value> out;
    for (const auto& b : backtests) {
      if (b["owner_id"].asString() == owner_id && static_cast<std::int32_t>(out.size()) < limit) {
        out.push_back(b);
      }
    }
    return out;
  }

  void save_strategy_comparison(const tickr::backtesting::StrategyComparison& cmp) override {
    std::lock_guard<std::mutex> lock(mu);
    Json::Value j(Json::objectValue);
    j["comparison_id"] = cmp.comparison_id;
    j["owner_id"] = cmp.owner_id;
    j["best_run_id"] = cmp.best_run_id;
    comparisons.push_back(j);
  }

  std::vector<Json::Value> list_comparisons(const std::string& owner_id, std::int32_t limit) override {
    std::lock_guard<std::mutex> lock(mu);
    std::vector<Json::Value> out;
    for (const auto& c : comparisons) {
      if (c["owner_id"].asString() == owner_id && static_cast<std::int32_t>(out.size()) < limit) {
        out.push_back(c);
      }
    }
    return out;
  }

  void save_report(const tickr::persistence::AnalyticsReportDoc& doc) override {
    std::lock_guard<std::mutex> lock(mu);
    Json::Value j(Json::objectValue);
    j["report_id"] = doc.report_id;
    j["owner_id"] = doc.owner_id;
    j["report_type"] = doc.report_type;
    j["summary"] = doc.summary;
    reports.push_back(j);
  }

  std::vector<Json::Value> list_reports(const std::string& owner_id, std::int32_t limit) override {
    std::lock_guard<std::mutex> lock(mu);
    std::vector<Json::Value> out;
    for (const auto& r : reports) {
      if (r["owner_id"].asString() == owner_id && static_cast<std::int32_t>(out.size()) < limit) {
        out.push_back(r);
      }
    }
    return out;
  }

  void save_scenario(const tickr::persistence::SimulationScenarioDoc& doc) override {
    std::lock_guard<std::mutex> lock(mu);
    Json::Value j(Json::objectValue);
    j["scenario_id"] = doc.scenario_id;
    j["owner_id"] = doc.owner_id;
    j["name"] = doc.name;
    j["regime"] = doc.regime;
    j["symbol"] = doc.symbol;
    scenarios.push_back(j);
  }

  std::vector<Json::Value> list_scenarios(const std::string& owner_id, std::int32_t limit) override {
    std::lock_guard<std::mutex> lock(mu);
    std::vector<Json::Value> out;
    for (const auto& s : scenarios) {
      if (s["owner_id"].asString() == owner_id && static_cast<std::int32_t>(out.size()) < limit) {
        out.push_back(s);
      }
    }
    return out;
  }
};

class FakeMarketData final : public tickr::market::MarketDataSource {
 public:
  std::vector<tickr::market::Candle> fetch_candles(
      const std::string& /*symbol*/,
      const std::string& /*interval*/,
      std::int32_t limit) override {
    const std::size_t n = static_cast<std::size_t>(std::max<std::int32_t>(limit, 80));
    std::vector<tickr::market::Candle> out;
    out.reserve(n);
    for (std::size_t i = 0; i < n; ++i) {
      const double px = 100.0 + 12.0 * std::sin(static_cast<double>(i) * 0.25) + 0.1 * static_cast<double>(i);
      tickr::market::Candle c;
      c.timestamp = "2026-12-01T00:" + std::to_string(i) + ":00Z";
      c.open = px * 0.995;
      c.high = px * 1.01;
      c.low = px * 0.99;
      c.close = px;
      c.volume = 1000 + static_cast<std::int64_t>(i * 10);
      out.push_back(c);
    }
    return out;
  }
};

struct HttpResp {
  int status{0};
  std::string body;
};

HttpResp send_http(
    std::uint16_t port,
    const std::string& method,
    const std::string& path,
    const std::string& body = "",
    const std::string& user_id = "") {
  const int fd = ::socket(AF_INET, SOCK_STREAM, 0);
  if (fd < 0) {
    throw std::runtime_error("socket failed");
  }
  struct sockaddr_in addr {};
  addr.sin_family = AF_INET;
  addr.sin_port = htons(port);
  ::inet_pton(AF_INET, "127.0.0.1", &addr.sin_addr);
  if (::connect(fd, reinterpret_cast<struct sockaddr*>(&addr), sizeof(addr)) != 0) {
    ::close(fd);
    throw std::runtime_error("connect failed");
  }

  std::ostringstream req;
  req << method << ' ' << path << " HTTP/1.1\r\n"
      << "Host: 127.0.0.1\r\n"
      << "Content-Type: application/json\r\n"
      << "Content-Length: " << body.size() << "\r\n";
  if (!user_id.empty()) {
    req << "X-Verified-User-ID: " << user_id << "\r\n";
  }
  req << "Connection: close\r\n\r\n" << body;
  const std::string raw_req = req.str();
  std::size_t off = 0;
  while (off < raw_req.size()) {
    const ssize_t n = ::send(fd, raw_req.data() + off, raw_req.size() - off, 0);
    if (n <= 0) break;
    off += static_cast<std::size_t>(n);
  }

  std::string raw_resp;
  char buf[4096];
  while (true) {
    const ssize_t n = ::recv(fd, buf, sizeof(buf), 0);
    if (n <= 0) break;
    raw_resp.append(buf, static_cast<std::size_t>(n));
  }
  ::close(fd);

  const auto sep = raw_resp.find("\r\n\r\n");
  HttpResp out;
  if (sep == std::string::npos) return out;
  const std::string hdrs = raw_resp.substr(0, sep);
  out.body = raw_resp.substr(sep + 4);
  std::istringstream hss(hdrs);
  std::string proto;
  hss >> proto >> out.status;
  return out;
}

Json::Value parse_json(const std::string& text) {
  Json::CharReaderBuilder b;
  std::unique_ptr<Json::CharReader> reader(b.newCharReader());
  Json::Value root;
  std::string errs;
  if (!reader->parse(text.data(), text.data() + text.size(), &root, &errs)) {
    return Json::Value(Json::nullValue);
  }
  return root;
}

} // namespace

TEST(AnalyticsServiceHttpTest, EndToEndHttpRoutesOwnerIsolationAndValidation) {
  InMemoryRepo repo;
  FakeMarketData market;
  tickr::analytics::AnalyticsCoordinator coordinator(repo, market);
  tickr::transport::HttpServer server(coordinator, 2);

  server.start("127.0.0.1", 0);
  const auto port = server.bound_port();
  ASSERT_GT(port, 0);

  const auto h = send_http(port, "GET", "/healthz");
  EXPECT_EQ(h.status, 200);
  EXPECT_EQ(parse_json(h.body)["status"].asString(), "ok");

  EXPECT_EQ(send_http(port, "GET", "/readyz").status, 200);
  repo.ready = false;
  EXPECT_EQ(send_http(port, "GET", "/readyz").status, 503);
  repo.ready = true;

  // Missing inputs rejected cleanly with 400
  EXPECT_EQ(send_http(port, "POST", "/api/v1/analytics/indicators", "{}").status, 400);

  // Compute technical indicators from MarketDataSource symbol
  const auto ind = send_http(port, "POST", "/api/v1/analytics/indicators",
                             R"({"symbol":"NSE-SIM:TCS","limit":80})");
  EXPECT_EQ(ind.status, 200);
  const auto ind_j = parse_json(ind.body);
  EXPECT_EQ(ind_j["count"].asInt(), 80);
  EXPECT_TRUE(ind_j.isMember("sma"));
  EXPECT_TRUE(ind_j.isMember("rsi"));
  EXPECT_TRUE(ind_j.isMember("macd"));
  EXPECT_TRUE(ind_j.isMember("bollinger"));

  // Risk & Regime analysis
  const auto risk_r = send_http(port, "POST", "/api/v1/analytics/risk",
                                R"({"symbol":"NSE-SIM:TCS","limit":80})");
  EXPECT_EQ(risk_r.status, 200);
  EXPECT_TRUE(parse_json(risk_r.body).isMember("sharpe_ratio"));
  EXPECT_TRUE(parse_json(risk_r.body).isMember("volume_statistics"));

  const auto reg_r = send_http(port, "POST", "/api/v1/analytics/regime",
                               R"({"symbol":"NSE-SIM:TCS","limit":80})");
  EXPECT_EQ(reg_r.status, 200);
  EXPECT_TRUE(parse_json(reg_r.body).isMember("regime"));

  // Auth / verified user enforcement
  EXPECT_EQ(send_http(port, "POST", "/api/v1/analytics/strategies", R"({"name":"Unauth"})").status, 401);

  // Strategy creation & owner isolation
  const auto s1 = send_http(port, "POST", "/api/v1/analytics/strategies",
                            R"({"name":"MA Cross 5/15","strategy_type":"MA_CROSSOVER","fast_period":5,"slow_period":15})",
                            "user-a");
  EXPECT_EQ(s1.status, 201);
  EXPECT_EQ(parse_json(send_http(port, "GET", "/api/v1/analytics/strategies", "", "user-b").body)["strategies"].size(), 0u);
  EXPECT_EQ(parse_json(send_http(port, "GET", "/api/v1/analytics/strategies", "", "user-a").body)["strategies"].size(), 1u);

  // Execute two backtests & verify reports + isolation + comparison
  const auto b1 = send_http(port, "POST", "/api/v1/analytics/backtests",
                            R"({"symbol":"NSE-SIM:TCS","strategy_type":"MA_CROSSOVER","fast_period":4,"slow_period":12})",
                            "user-a");
  EXPECT_EQ(b1.status, 201);
  const std::string run_id1 = parse_json(b1.body)["run_id"].asString();
  EXPECT_FALSE(run_id1.empty());

  const auto b2 = send_http(port, "POST", "/api/v1/analytics/backtests",
                            R"({"symbol":"NSE-SIM:TCS","strategy_type":"RSI_MEAN_REVERSION","rsi_period":10,"rsi_oversold":35,"rsi_overbought":65})",
                            "user-a");
  EXPECT_EQ(b2.status, 201);
  const std::string run_id2 = parse_json(b2.body)["run_id"].asString();

  EXPECT_EQ(send_http(port, "GET", "/api/v1/analytics/backtests/" + run_id1, "", "user-a").status, 200);
  EXPECT_EQ(send_http(port, "GET", "/api/v1/analytics/backtests/" + run_id1, "", "user-b").status, 404);

  const auto cmp = send_http(port, "POST", "/api/v1/analytics/comparisons",
                             "{\"run_ids\":[\"" + run_id1 + "\",\"" + run_id2 + "\"]}",
                             "user-a");
  EXPECT_EQ(cmp.status, 201);
  EXPECT_EQ(parse_json(cmp.body)["ranked_entries"].size(), 2u);

  const auto rpts = send_http(port, "GET", "/api/v1/analytics/reports", "", "user-a");
  EXPECT_EQ(rpts.status, 200);
  EXPECT_EQ(parse_json(rpts.body)["reports"].size(), 2u);

  const auto scen = send_http(port, "POST", "/api/v1/analytics/scenarios",
                              R"({"name":"Crash Stress","regime":"CRASH","symbol":"NSE-SIM:TCS","shock_pct":-15.0})",
                              "user-a");
  EXPECT_EQ(scen.status, 201);
  EXPECT_EQ(parse_json(send_http(port, "GET", "/api/v1/analytics/scenarios", "", "user-a").body)["scenarios"].size(), 1u);

  const auto met = send_http(port, "GET", "/metrics");
  EXPECT_EQ(met.status, 200);
  EXPECT_NE(met.body.find("analytics_backtests_executed_total 2"), std::string::npos);

  server.stop();
}

TEST(AnalyticsBenchmarkTest, BacktestAndIndicators10kCandlesPerformance) {
  constexpr std::size_t kBars = 10000;
  std::vector<tickr::market::Candle> candles;
  std::vector<double> closes;
  candles.reserve(kBars);
  closes.reserve(kBars);
  for (std::size_t i = 0; i < kBars; ++i) {
    const double px = 1000.0 + 40.0 * std::sin(static_cast<double>(i) * 0.03) + 0.02 * static_cast<double>(i);
    tickr::market::Candle c;
    c.timestamp = std::to_string(i);
    c.open = px * 0.998;
    c.high = px * 1.005;
    c.low = px * 0.995;
    c.close = px;
    c.volume = 5000;
    candles.push_back(c);
    closes.push_back(px);
  }

  tickr::backtesting::BacktestEngine engine;
  tickr::backtesting::StrategyConfig cfg;
  cfg.strategy_type = "MA_CROSSOVER";
  cfg.fast_period = 12;
  cfg.slow_period = 26;
  cfg.use_ema = true;

  const auto t0 = std::chrono::steady_clock::now();
  const auto res = engine.run("bench-run", "bench-user", "NSE-SIM", "BENCH", candles, cfg);
  const auto sma = tickr::indicators::compute_sma(closes, 20);
  const auto rsi = tickr::indicators::compute_rsi(closes, 14);
  const auto macd = tickr::indicators::compute_macd(closes);
  const auto bb = tickr::indicators::compute_bollinger_bands(closes);
  const auto ms = std::chrono::duration_cast<std::chrono::milliseconds>(
                      std::chrono::steady_clock::now() - t0)
                      .count();

  std::cout << "[BENCHMARK] 10,000-candle EMA crossover backtest + SMA/RSI/MACD/Bollinger completed in "
            << ms << " ms (" << res.trades.size() << " trades)\n";

  EXPECT_EQ(res.equity_curve.size(), kBars);
  EXPECT_EQ(sma.size(), kBars);
  EXPECT_EQ(rsi.size(), kBars);
  EXPECT_EQ(macd.size(), kBars);
  EXPECT_EQ(bb.size(), kBars);
  EXPECT_LT(ms, 2000);
}

TEST(AnalyticsServiceSecurityTest, RejectsCrlfPathInjectionAndIntegerNarrowingBypass) {
  InMemoryRepo repo;
  FakeMarketData market;
  tickr::analytics::AnalyticsCoordinator coord(repo, market);

  Json::Value bad_limit(Json::objectValue);
  bad_limit["symbol"] = "NSE-SIM:TCS";
  bad_limit["limit"] = static_cast<Json::UInt64>(4294967297ULL); // 2^32 + 1 truncated to 1 before fix
  EXPECT_THROW((void)coord.compute_indicators(bad_limit), tickr::analytics::AnalyticsValidationError);

  Json::Value float_limit(Json::objectValue);
  float_limit["symbol"] = "NSE-SIM:TCS";
  float_limit["limit"] = 3.5;
  EXPECT_THROW((void)coord.compute_indicators(float_limit), tickr::analytics::AnalyticsValidationError);

  Json::Value crlf_symbol(Json::objectValue);
  crlf_symbol["symbol"] = "TCS\r\nHost: evil";
  EXPECT_THROW((void)coord.compute_indicators(crlf_symbol), tickr::analytics::AnalyticsValidationError);

  Json::Value crlf_interval(Json::objectValue);
  crlf_interval["symbol"] = "NSE-SIM:TCS";
  crlf_interval["interval"] = "1m HTTP/1.1\r\n";
  EXPECT_THROW((void)coord.compute_indicators(crlf_interval), tickr::analytics::AnalyticsValidationError);

  tickr::market::HttpMarketDataClient client("http://127.0.0.1:8083");
  EXPECT_THROW((void)client.fetch_candles("TCS\r\nHost: evil", "1m", 10), std::invalid_argument);
  EXPECT_THROW((void)client.fetch_candles("../../etc", "1m", 10), std::invalid_argument);
  EXPECT_THROW((void)client.fetch_candles("TCS", "1m\r\nX: y", 10), std::invalid_argument);
}

// Minimal market-data-api stand-in that behaves like Go's net/http: 1000-row pages, newest first,
// and chunked bodies for HTTP/1.1 clients.
TEST(HttpMarketDataClientTest, PagesBeyondApiLimitWithoutChunkedEncoding) {
  const int lfd = ::socket(AF_INET, SOCK_STREAM, 0);
  ASSERT_GE(lfd, 0);
  struct sockaddr_in addr {};
  addr.sin_family = AF_INET;
  addr.sin_addr.s_addr = htonl(INADDR_LOOPBACK);
  ASSERT_EQ(::bind(lfd, reinterpret_cast<struct sockaddr*>(&addr), sizeof(addr)), 0);
  ASSERT_EQ(::listen(lfd, 4), 0);
  socklen_t len = sizeof(addr);
  ASSERT_EQ(::getsockname(lfd, reinterpret_cast<struct sockaddr*>(&addr), &len), 0);

  std::vector<std::string> requests;
  std::thread server([&]() {
    for (int i = 0; i < 2; ++i) {
      const int cfd = ::accept(lfd, nullptr, nullptr);
      if (cfd < 0) return;
      std::string req;
      char buf[1024];
      while (req.find("\r\n\r\n") == std::string::npos) {
        const ssize_t n = ::recv(cfd, buf, sizeof(buf), 0);
        if (n <= 0) break;
        req.append(buf, static_cast<std::size_t>(n));
      }
      requests.push_back(req.substr(0, req.find("\r\n")));
      const int rows = i == 0 ? 1000 : 500;
      const int newest = i == 0 ? 9999 : 8999;
      std::string body = "{\"candles\":[";
      for (int r = 0; r < rows; ++r) {
        body += (r ? "," : "") + std::string("{\"open_time\":\"T") + std::to_string(newest - r) + "\",\"close\":\"1.50\",\"volume\":1}";
      }
      body += "]}";
      const std::string resp = "HTTP/1.0 200 OK\r\n\r\n" + body;
      std::size_t off = 0;
      while (off < resp.size()) {
        const ssize_t n = ::send(cfd, resp.data() + off, resp.size() - off, MSG_NOSIGNAL);
        if (n <= 0) break;
        off += static_cast<std::size_t>(n);
      }
      ::close(cfd);
    }
  });

  tickr::market::HttpMarketDataClient client("http://127.0.0.1:" + std::to_string(ntohs(addr.sin_port)));
  const auto candles = client.fetch_candles("TCS", "1m", 1500);
  server.join();
  ::close(lfd);

  ASSERT_EQ(candles.size(), 1500U);
  EXPECT_EQ(candles.front().timestamp, "T8500");
  EXPECT_EQ(candles.back().timestamp, "T9999");
  ASSERT_EQ(requests.size(), 2U);
  EXPECT_EQ(requests[0], "GET /api/v1/market/candles/TCS?interval=1m&limit=1000&offset=0 HTTP/1.0");
  EXPECT_EQ(requests[1], "GET /api/v1/market/candles/TCS?interval=1m&limit=500&offset=1000 HTTP/1.0");
}

TEST(AnalyticsAnnualizationTest, UsesCandleIntervalForDefaultPeriodsPerYear) {
  InMemoryRepo repo;
  FakeMarketData market;
  tickr::analytics::AnalyticsCoordinator coordinator(repo, market);
  auto volatility = [&](const char* interval) {
    Json::Value req(Json::objectValue);
    req["symbol"] = "TCS";
    req["interval"] = interval;
    return coordinator.compute_risk_metrics(req)["annualized_volatility_pct"].asDouble();
  };
  const double daily = volatility("1d");
  ASSERT_GT(daily, 0.0);
  EXPECT_NEAR(volatility("1m") / daily, std::sqrt(390.0), 1e-6);
  EXPECT_NEAR(volatility("1h") / daily, std::sqrt(6.5), 1e-6);
}

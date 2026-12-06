#include "backtesting/backtest_engine.hpp"
#include "persistence/bson.hpp"
#include "persistence/mongo_client.hpp"

#include <cstdlib>
#include <gtest/gtest.h>
#include <limits>
#include <memory>
#include <string>

namespace {

TEST(BsonCodecTest, RoundTripTypesAndJsonConversion) {
  auto sub = std::make_shared<tickr::persistence::BsonDocument>();
  sub->add("fast", tickr::persistence::BsonValue(std::int32_t{12}));

  auto arr = std::make_shared<tickr::persistence::BsonArray>();
  arr->push(tickr::persistence::BsonValue(std::string("r1")))
      .push(tickr::persistence::BsonValue(std::string("r2")));

  tickr::persistence::BsonDocument doc;
  doc.add("str", tickr::persistence::BsonValue(std::string("tickr")))
      .add("i32", tickr::persistence::BsonValue(std::int32_t{1}))
      .add("i64", tickr::persistence::BsonValue(std::int64_t{9876543210LL}))
      .add("dbl", tickr::persistence::BsonValue(3.14159))
      .add("flag", tickr::persistence::BsonValue(true))
      .add("dt", tickr::persistence::BsonUtcDate{1700000000000LL}.millis_since_epoch ? tickr::persistence::BsonValue(tickr::persistence::BsonUtcDate{1700000000000LL}) : tickr::persistence::BsonValue{})
      .add("nested", tickr::persistence::BsonValue(sub))
      .add("list", tickr::persistence::BsonValue(arr));

  const auto encoded = doc.encode();
  const auto decoded = tickr::persistence::BsonDocument::decode(encoded);

  EXPECT_EQ(decoded.find("str")->as_string(), "tickr");
  EXPECT_EQ(decoded.find("i32")->as_int64(), 1);
  EXPECT_EQ(decoded.find("i64")->as_int64(), 9876543210LL);
  EXPECT_NEAR(decoded.find("dbl")->as_double(), 3.14159, 1e-9);
  EXPECT_TRUE(decoded.find("flag")->as_bool());
  EXPECT_EQ(decoded.find("nested")->as_doc()->find("fast")->as_int64(), 12);
  ASSERT_EQ(decoded.find("list")->as_array()->items.size(), 2U);

  const auto j = decoded.to_json();
  EXPECT_EQ(j["str"].asString(), "tickr");
  EXPECT_EQ(j["list"].size(), 2U);

  const auto cfg = tickr::persistence::parse_mongo_uri(
      "mongodb://tickr:tickr_dev_password@127.0.0.1:27017/?authSource=admin",
      "tickr_analytics");
  EXPECT_EQ(cfg.username, "tickr");
  EXPECT_EQ(cfg.password, "tickr_dev_password");
  EXPECT_EQ(cfg.host, "127.0.0.1");
  EXPECT_EQ(cfg.port, 27017);
  EXPECT_EQ(cfg.auth_source, "admin");
  EXPECT_EQ(cfg.database, "tickr_analytics");
}

TEST(MongoClientIntegrationTest, PersistsStrictValidatedCollections) {
  const char* flag = std::getenv("TICKR_INTEGRATION_TESTS");
  if (flag == nullptr || std::string(flag) != "1") {
    GTEST_SKIP() << "skipping live MongoDB integration test; set TICKR_INTEGRATION_TESTS=1";
  }

  const char* uri_env = std::getenv("MONGO_URI");
  const std::string uri = uri_env ? uri_env : "mongodb://tickr:tickr_dev_password@127.0.0.1:27017/?authSource=admin";
  const char* db_env = std::getenv("MONGO_DATABASE");
  const std::string db = db_env ? db_env : "tickr_analytics";

  tickr::persistence::MongoClient client(uri, db);
  ASSERT_TRUE(client.ping());

  tickr::persistence::StrategyDefinitionDoc sdoc;
  sdoc.strategy_id = "cpp-strat-test-1";
  sdoc.owner_id = "cpp-owner-1";
  sdoc.name = "ASan MA Crossover";
  sdoc.strategy_type = "MA_CROSSOVER";
  sdoc.description = "Phase 8 C++20 verified strategy";
  EXPECT_NO_THROW(client.save_strategy(sdoc));

  const auto strats = client.list_strategies("cpp-owner-1", 10);
  EXPECT_GE(strats.size(), 1U);

  std::vector<tickr::market::Candle> candles;
  for (int i = 0; i < 20; ++i) {
    const double p = 100.0 + static_cast<double>((i < 8) ? -i : (i - 8) * 2);
    candles.push_back(tickr::market::Candle{"2026-12-01T00:00:00Z", p, p + 1.0, p - 1.0, p, 500});
  }
  tickr::backtesting::BacktestEngine engine;
  tickr::backtesting::StrategyConfig cfg;
  cfg.strategy_id = sdoc.strategy_id;
  cfg.fast_period = 3;
  cfg.slow_period = 6;
  const auto res1 = engine.run("cpp-run-1", "cpp-owner-1", "NSE-SIM", "RELIANCE", candles, cfg);
  auto cfg2 = cfg;
  cfg2.use_ema = true;
  const auto res2 = engine.run("cpp-run-2", "cpp-owner-1", "NSE-SIM", "RELIANCE", candles, cfg2);

  EXPECT_NO_THROW(client.save_backtest_run(res1));
  EXPECT_NO_THROW(client.save_backtest_run(res2));

  const auto loaded = client.get_backtest_run("cpp-owner-1", "cpp-run-1");
  ASSERT_TRUE(loaded.has_value());
  EXPECT_EQ((*loaded)["run_id"].asString(), "cpp-run-1");

  const auto cmp = tickr::backtesting::compare_backtest_runs("cpp-cmp-1", "cpp-owner-1", {res1, res2});
  EXPECT_NO_THROW(client.save_strategy_comparison(cmp));

  tickr::persistence::AnalyticsReportDoc rdoc;
  rdoc.report_id = "cpp-rep-1";
  rdoc.owner_id = "cpp-owner-1";
  rdoc.report_type = "BACKTEST_SUMMARY";
  rdoc.summary["best_run_id"] = cmp.best_run_id;
  EXPECT_NO_THROW(client.save_report(rdoc));
}

TEST(BsonCodecTest, ExtremeDatesAndNonFiniteInt64ConversionsAreSafe) {
  EXPECT_EQ(tickr::persistence::BsonValue(std::numeric_limits<double>::quiet_NaN()).as_int64(-42), -42);
  EXPECT_EQ(tickr::persistence::BsonValue(std::numeric_limits<double>::infinity()).as_int64(-42), -42);
  EXPECT_EQ(tickr::persistence::BsonValue(1e25).as_int64(-42), -42);

  tickr::persistence::BsonDocument doc;
  doc.add("huge_date", tickr::persistence::BsonValue(tickr::persistence::BsonUtcDate{std::numeric_limits<std::int64_t>::max()}));
  const auto j = doc.to_json();
  EXPECT_TRUE(j["huge_date"].isString());
  EXPECT_FALSE(j["huge_date"].asString().empty());
}

} // namespace

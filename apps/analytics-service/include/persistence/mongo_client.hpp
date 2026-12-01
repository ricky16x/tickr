#pragma once

#include "backtesting/backtest_engine.hpp"
#include "persistence/bson.hpp"

#include <cstdint>
#include <memory>
#include <mutex>
#include <optional>
#include <string>
#include <vector>

namespace tickr::persistence {

struct MongoUriConfig {
  std::string host{"localhost"};
  std::uint16_t port{27017};
  std::string username;
  std::string password;
  std::string auth_source{"admin"};
  std::string database{"tickr_analytics"};
};

struct StrategyDefinitionDoc {
  std::string strategy_id;
  std::string owner_id;
  std::string name;
  std::string strategy_type{"MA_CROSSOVER"};
  std::int32_t schema_version{1};
  tickr::backtesting::StrategyConfig config;
  std::string description;
  BsonUtcDate created_at{BsonUtcDate::now()};
  BsonUtcDate updated_at{BsonUtcDate::now()};
};

struct AnalyticsReportDoc {
  std::string report_id;
  std::string owner_id;
  std::string report_type;
  std::int32_t schema_version{1};
  Json::Value summary;
  BsonUtcDate created_at{BsonUtcDate::now()};
};

struct SimulationScenarioDoc {
  std::string scenario_id;
  std::string owner_id;
  std::string name;
  std::string regime{"NORMAL"};
  std::string symbol;
  double drift_annualized_pct{0.0};
  double volatility_annualized_pct{0.0};
  double shock_pct{0.0};
  std::string description;
  std::int32_t schema_version{1};
  BsonUtcDate created_at{BsonUtcDate::now()};
};

class AnalyticsRepository {
 public:
  virtual ~AnalyticsRepository() = default;

  virtual bool ping() = 0;
  virtual void save_strategy(const StrategyDefinitionDoc& doc) = 0;
  [[nodiscard]] virtual std::vector<Json::Value> list_strategies(const std::string& owner_id, std::int32_t limit = 50) = 0;
  virtual void save_backtest_run(const tickr::backtesting::BacktestResult& res, const std::string& status = "COMPLETED") = 0;
  [[nodiscard]] virtual std::optional<Json::Value> get_backtest_run(const std::string& owner_id, const std::string& run_id) = 0;
  [[nodiscard]] virtual std::vector<Json::Value> list_backtest_runs(const std::string& owner_id, std::int32_t limit = 50) = 0;
  virtual void save_strategy_comparison(const tickr::backtesting::StrategyComparison& cmp) = 0;
  [[nodiscard]] virtual std::vector<Json::Value> list_comparisons(const std::string& owner_id, std::int32_t limit = 50) = 0;
  virtual void save_report(const AnalyticsReportDoc& doc) = 0;
  [[nodiscard]] virtual std::vector<Json::Value> list_reports(const std::string& owner_id, std::int32_t limit = 50) = 0;
  virtual void save_scenario(const SimulationScenarioDoc& doc) = 0;
  [[nodiscard]] virtual std::vector<Json::Value> list_scenarios(const std::string& owner_id, std::int32_t limit = 50) = 0;
};

[[nodiscard]] MongoUriConfig parse_mongo_uri(const std::string& uri, const std::string& db_name);

class MongoClient final : public AnalyticsRepository {
 public:
  MongoClient(const std::string& uri, const std::string& db_name);
  ~MongoClient() override;

  MongoClient(const MongoClient&) = delete;
  MongoClient& operator=(const MongoClient&) = delete;

  bool ping() override;
  void save_strategy(const StrategyDefinitionDoc& doc) override;
  [[nodiscard]] std::vector<Json::Value> list_strategies(const std::string& owner_id, std::int32_t limit = 50) override;
  void save_backtest_run(const tickr::backtesting::BacktestResult& res, const std::string& status = "COMPLETED") override;
  [[nodiscard]] std::optional<Json::Value> get_backtest_run(const std::string& owner_id, const std::string& run_id) override;
  [[nodiscard]] std::vector<Json::Value> list_backtest_runs(const std::string& owner_id, std::int32_t limit = 50) override;
  void save_strategy_comparison(const tickr::backtesting::StrategyComparison& cmp) override;
  [[nodiscard]] std::vector<Json::Value> list_comparisons(const std::string& owner_id, std::int32_t limit = 50) override;
  void save_report(const AnalyticsReportDoc& doc) override;
  [[nodiscard]] std::vector<Json::Value> list_reports(const std::string& owner_id, std::int32_t limit = 50) override;
  void save_scenario(const SimulationScenarioDoc& doc) override;
  [[nodiscard]] std::vector<Json::Value> list_scenarios(const std::string& owner_id, std::int32_t limit = 50) override;

  [[nodiscard]] BsonDocument run_command(const BsonDocument& cmd);

 private:
  void ensure_connected_locked();
  void disconnect_locked() noexcept;
  void authenticate_scram_sha256_locked();
  [[nodiscard]] BsonDocument send_op_msg_locked(const BsonDocument& cmd);
  [[nodiscard]] std::vector<Json::Value> find_docs(
      const std::string& collection,
      std::shared_ptr<BsonDocument> filter,
      std::shared_ptr<BsonDocument> sort,
      std::int32_t limit);
  void upsert_doc(const std::string& collection, std::shared_ptr<BsonDocument> filter, std::shared_ptr<BsonDocument> doc);

  MongoUriConfig cfg_;
  std::mutex mu_;
  int sock_fd_{-1};
  std::int32_t next_req_id_{1};
};

} // namespace tickr::persistence

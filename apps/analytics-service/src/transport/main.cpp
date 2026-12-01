#include "analytics/analytics_service.hpp"
#include "analytics/engine_info.hpp"
#include "market/market_data_client.hpp"
#include "persistence/mongo_client.hpp"
#include "transport/http_server.hpp"

#include <atomic>
#include <chrono>
#include <csignal>
#include <cstdlib>
#include <iostream>
#include <string>
#include <thread>

namespace {

std::atomic<bool> g_shutdown_requested{false};

void handle_signal(int /*sig*/) {
  g_shutdown_requested.store(true);
}

std::string env_or(const char* name, const std::string& fallback) {
  const char* val = std::getenv(name);
  if (val == nullptr || std::string(val).empty()) {
    return fallback;
  }
  return val;
}

std::pair<std::string, std::uint16_t> parse_listen_addr(const std::string& addr) {
  std::string host = "0.0.0.0";
  std::uint16_t port = 8091;
  const auto colon = addr.rfind(':');
  if (colon != std::string::npos) {
    const std::string h = addr.substr(0, colon);
    if (!h.empty()) {
      host = h;
    }
    const int p = std::stoi(addr.substr(colon + 1));
    if (p > 0 && p <= 65535) {
      port = static_cast<std::uint16_t>(p);
    }
  }
  return {host, port};
}

} // namespace

int main(int argc, char** argv) {
  const auto info = tickr::analytics::get_engine_info();
  for (int i = 1; i < argc; ++i) {
    if (std::string(argv[i]) == "--version") {
      std::cout << "{\"service\":\"" << info.name
                << "\",\"version\":\"" << info.version
                << "\",\"standard\":\"" << info.cpp_standard << "\"}\n";
      return 0;
    }
  }

  std::signal(SIGINT, handle_signal);
  std::signal(SIGTERM, handle_signal);

  const std::string mongo_uri = env_or("MONGO_URI", "mongodb://tickr:tickr_dev_password@localhost:27017/?authSource=admin");
  const std::string mongo_db = env_or("MONGO_DATABASE", "tickr_analytics");
  const std::string market_url = env_or("MARKET_DATA_HTTP_URL", "http://127.0.0.1:8083");
  const auto [bind_host, bind_port] = parse_listen_addr(env_or("ANALYTICS_HTTP_ADDR", ":8091"));

  tickr::persistence::MongoClient mongo(mongo_uri, mongo_db);
  tickr::market::HttpMarketDataClient market(market_url);
  tickr::analytics::AnalyticsCoordinator coordinator(mongo, market);
  tickr::transport::HttpServer server(coordinator, 4);

  server.start(bind_host, bind_port);
  std::cout << "{\"service\":\"" << info.name
            << "\",\"version\":\"" << info.version
            << "\",\"standard\":\"" << info.cpp_standard
            << "\",\"status\":\"listening\",\"port\":" << server.bound_port() << "}" << std::endl;

  while (!g_shutdown_requested.load()) {
    std::this_thread::sleep_for(std::chrono::milliseconds(100));
  }

  server.stop();
  return 0;
}

#pragma once

#include "analytics/analytics_service.hpp"

#include <atomic>
#include <condition_variable>
#include <cstdint>
#include <mutex>
#include <queue>
#include <string>
#include <thread>
#include <vector>

namespace tickr::transport {

class HttpServer {
 public:
  explicit HttpServer(tickr::analytics::AnalyticsCoordinator& coordinator, std::size_t num_workers = 4);
  ~HttpServer();

  HttpServer(const HttpServer&) = delete;
  HttpServer& operator=(const HttpServer&) = delete;

  void start(const std::string& bind_host, std::uint16_t port);
  void stop();

  [[nodiscard]] std::uint16_t bound_port() const noexcept { return bound_port_; }
  [[nodiscard]] std::string format_prometheus_metrics() const;

 private:
  void accept_loop();
  void worker_loop();
  void handle_client(int client_fd);
  void dispatch(
      const std::string& method,
      const std::string& path,
      const std::string& query,
      const std::string& user_id,
      const std::string& body,
      int& status_out,
      std::string& content_type_out,
      std::string& resp_body_out);

  tickr::analytics::AnalyticsCoordinator& coordinator_;
  std::size_t num_workers_;
  int listen_fd_{-1};
  std::uint16_t bound_port_{0};

  std::atomic<bool> running_{false};
  std::thread accept_thread_;
  std::vector<std::thread> workers_;

  std::mutex queue_mu_;
  std::condition_variable queue_cv_;
  std::queue<int> conn_queue_;

  std::atomic<std::uint64_t> http_requests_total_{0};
  std::atomic<std::uint64_t> http_errors_total_{0};
};

} // namespace tickr::transport

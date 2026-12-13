#include "transport/http_server.hpp"

#include "analytics/engine_info.hpp"

#include <algorithm>
#include <arpa/inet.h>
#include <cctype>
#include <cerrno>
#include <cstring>
#include <netdb.h>
#include <poll.h>
#include <sstream>
#include <stdexcept>
#include <sys/socket.h>
#include <sys/time.h>
#include <unistd.h>
#include <unordered_map>

namespace tickr::transport {

namespace {

constexpr std::size_t kMaxRequestBytes = 2 * 1024 * 1024;
constexpr std::size_t kMaxQueueDepth = 256;

std::string to_lower_ascii(std::string s) {
  std::transform(s.begin(), s.end(), s.begin(), [](unsigned char ch) {
    return static_cast<char>(std::tolower(ch));
  });
  return s;
}

std::string trim_ascii(const std::string& s) {
  std::size_t start = 0;
  while (start < s.size() && (s[start] == ' ' || s[start] == '\t' || s[start] == '\r' || s[start] == '\n')) {
    ++start;
  }
  std::size_t end = s.size();
  while (end > start && (s[end - 1] == ' ' || s[end - 1] == '\t' || s[end - 1] == '\r' || s[end - 1] == '\n')) {
    --end;
  }
  return s.substr(start, end - start);
}

std::string status_reason(int code) {
  switch (code) {
    case 200: return "OK";
    case 201: return "Created";
    case 400: return "Bad Request";
    case 401: return "Unauthorized";
    case 404: return "Not Found";
    case 405: return "Method Not Allowed";
    case 413: return "Payload Too Large";
    case 502: return "Bad Gateway";
    case 503: return "Service Unavailable";
    default: return "Internal Server Error";
  }
}

std::string json_error(const std::string& message) {
  Json::Value err(Json::objectValue);
  err["error"] = message;
  Json::StreamWriterBuilder w;
  w["indentation"] = "";
  return Json::writeString(w, err);
}

std::string json_to_compact_string(const Json::Value& v) {
  Json::StreamWriterBuilder w;
  w["indentation"] = "";
  return Json::writeString(w, v);
}

Json::Value parse_json_body(const std::string& body) {
  if (trim_ascii(body).empty()) {
    return Json::Value(Json::objectValue);
  }
  Json::CharReaderBuilder b;
  std::unique_ptr<Json::CharReader> reader(b.newCharReader());
  Json::Value root;
  std::string errs;
  if (!reader->parse(body.data(), body.data() + body.size(), &root, &errs) || !root.isObject()) {
    throw tickr::analytics::AnalyticsValidationError("invalid JSON request body");
  }
  return root;
}

std::int32_t parse_limit_param(const std::string& query) {
  if (query.empty()) {
    return 50;
  }
  std::istringstream ss(query);
  std::string kv;
  while (std::getline(ss, kv, '&')) {
    if (kv.rfind("limit=", 0) == 0) {
      int v = 0;
      try {
        v = std::stoi(kv.substr(6));
      } catch (const std::exception&) {
        throw tickr::analytics::AnalyticsValidationError("'limit' must be an integer");
      }
      if (v > 0 && v <= 500) {
        return static_cast<std::int32_t>(v);
      }
    }
  }
  return 50;
}

void write_all_fd(int fd, const std::string& data) {
  std::size_t off = 0;
  while (off < data.size()) {
    const ssize_t n = ::send(fd, data.data() + off, data.size() - off, MSG_NOSIGNAL);
    if (n <= 0) {
      if (n < 0 && errno == EINTR) {
        continue;
      }
      break;
    }
    off += static_cast<std::size_t>(n);
  }
}

} // namespace

HttpServer::HttpServer(tickr::analytics::AnalyticsCoordinator& coordinator, std::size_t num_workers)
    : coordinator_(coordinator), num_workers_(std::max<std::size_t>(1, num_workers)) {}

HttpServer::~HttpServer() {
  stop();
}

void HttpServer::start(const std::string& bind_host, std::uint16_t port) {
  if (running_.load()) {
    return;
  }

  struct addrinfo hints {};
  hints.ai_family = AF_INET;
  hints.ai_socktype = SOCK_STREAM;
  hints.ai_flags = AI_PASSIVE;
  struct addrinfo* res = nullptr;
  const std::string host = bind_host.empty() ? "0.0.0.0" : bind_host;
  const std::string port_str = std::to_string(port);
  const int gai = ::getaddrinfo(host.c_str(), port_str.c_str(), &hints, &res);
  if (gai != 0 || res == nullptr) {
    throw std::runtime_error(std::string("failed resolving bind address: ") + gai_strerror(gai));
  }

  const int fd = ::socket(res->ai_family, res->ai_socktype, res->ai_protocol);
  if (fd < 0) {
    ::freeaddrinfo(res);
    throw std::runtime_error("failed creating HTTP listening socket");
  }
  const int yes = 1;
  ::setsockopt(fd, SOL_SOCKET, SO_REUSEADDR, &yes, sizeof(yes));

  if (::bind(fd, res->ai_addr, res->ai_addrlen) != 0) {
    ::close(fd);
    ::freeaddrinfo(res);
    throw std::runtime_error("failed binding analytics HTTP server to " + host + ":" + port_str);
  }
  ::freeaddrinfo(res);

  if (::listen(fd, 128) != 0) {
    ::close(fd);
    throw std::runtime_error("failed listening on analytics HTTP socket");
  }

  struct sockaddr_in bound_addr {};
  socklen_t addr_len = sizeof(bound_addr);
  if (::getsockname(fd, reinterpret_cast<struct sockaddr*>(&bound_addr), &addr_len) == 0) {
    bound_port_ = ntohs(bound_addr.sin_port);
  } else {
    bound_port_ = port;
  }

  listen_fd_ = fd;
  running_.store(true);

  workers_.reserve(num_workers_);
  for (std::size_t i = 0; i < num_workers_; ++i) {
    workers_.emplace_back(&HttpServer::worker_loop, this);
  }
  accept_thread_ = std::thread(&HttpServer::accept_loop, this);
}

void HttpServer::stop() {
  if (!running_.exchange(false)) {
    return;
  }
  const int lfd = listen_fd_;
  if (lfd >= 0) {
    // Shut down the listening socket to unblock poll()/accept() before joining accept_thread_,
    // and only close listen_fd_ afterwards so another thread cannot reuse the fd mid-accept.
    ::shutdown(lfd, SHUT_RDWR);
  }
  if (accept_thread_.joinable()) {
    accept_thread_.join();
  }
  if (listen_fd_ >= 0) {
    ::close(listen_fd_);
    listen_fd_ = -1;
  }
  {
    std::lock_guard<std::mutex> lock(queue_mu_);
    while (!conn_queue_.empty()) {
      ::close(conn_queue_.front());
      conn_queue_.pop();
    }
  }
  queue_cv_.notify_all();
  for (auto& w : workers_) {
    if (w.joinable()) {
      w.join();
    }
  }
  workers_.clear();
}

void HttpServer::accept_loop() {
  const int lfd = listen_fd_;
  if (lfd < 0) {
    return;
  }
  while (running_.load()) {
    struct pollfd pfd {};
    pfd.fd = lfd;
    pfd.events = POLLIN;
    const int pr = ::poll(&pfd, 1, 100);
    if (pr <= 0) {
      continue;
    }
    struct sockaddr_in cli_addr {};
    socklen_t cli_len = sizeof(cli_addr);
    const int cfd = ::accept(lfd, reinterpret_cast<struct sockaddr*>(&cli_addr), &cli_len);
    if (cfd < 0) {
      continue;
    }
    struct timeval tv {};
    tv.tv_sec = 5;
    tv.tv_usec = 0;
    ::setsockopt(cfd, SOL_SOCKET, SO_RCVTIMEO, &tv, sizeof(tv));
    ::setsockopt(cfd, SOL_SOCKET, SO_SNDTIMEO, &tv, sizeof(tv));

    std::lock_guard<std::mutex> lock(queue_mu_);
    if (conn_queue_.size() >= kMaxQueueDepth) {
      ::close(cfd);
      continue;
    }
    conn_queue_.push(cfd);
    queue_cv_.notify_one();
  }
}

void HttpServer::worker_loop() {
  while (true) {
    int cfd = -1;
    {
      std::unique_lock<std::mutex> lock(queue_mu_);
      queue_cv_.wait(lock, [this]() { return !running_.load() || !conn_queue_.empty(); });
      if (!running_.load() && conn_queue_.empty()) {
        return;
      }
      cfd = conn_queue_.front();
      conn_queue_.pop();
    }
    if (cfd >= 0) {
      handle_client(cfd);
      ::close(cfd);
    }
  }
}

void HttpServer::handle_client(int client_fd) {
  std::string raw;
  raw.reserve(4096);
  char buf[4096];

  std::size_t hdr_end = std::string::npos;
  while (hdr_end == std::string::npos && raw.size() < 65536) {
    const ssize_t n = ::recv(client_fd, buf, sizeof(buf), 0);
    if (n <= 0) {
      if (n < 0 && errno == EINTR) {
        continue;
      }
      return;
    }
    raw.append(buf, static_cast<std::size_t>(n));
    hdr_end = raw.find("\r\n\r\n");
  }
  if (hdr_end == std::string::npos) {
    return;
  }

  const std::string header_block = raw.substr(0, hdr_end);
  std::string body = raw.substr(hdr_end + 4);

  std::istringstream hss(header_block);
  std::string req_line;
  if (!std::getline(hss, req_line)) {
    return;
  }
  if (!req_line.empty() && req_line.back() == '\r') {
    req_line.pop_back();
  }
  std::istringstream rls(req_line);
  std::string method;
  std::string target;
  std::string proto;
  rls >> method >> target >> proto;

  std::unordered_map<std::string, std::string> headers;
  std::string line;
  while (std::getline(hss, line)) {
    if (!line.empty() && line.back() == '\r') {
      line.pop_back();
    }
    const auto colon = line.find(':');
    if (colon != std::string::npos) {
      headers[to_lower_ascii(trim_ascii(line.substr(0, colon)))] = trim_ascii(line.substr(colon + 1));
    }
  }

  std::size_t content_length = 0;
  if (const auto it = headers.find("content-length"); it != headers.end()) {
    try {
      const long long parsed = std::stoll(it->second);
      if (parsed < 0 || static_cast<std::size_t>(parsed) > kMaxRequestBytes) {
        const std::string resp_body = json_error("request payload exceeds maximum limit");
        const std::string resp =
            "HTTP/1.1 413 Payload Too Large\r\nContent-Type: application/json\r\nContent-Length: " +
            std::to_string(resp_body.size()) + "\r\nConnection: close\r\n\r\n" + resp_body;
        write_all_fd(client_fd, resp);
        return;
      }
      content_length = static_cast<std::size_t>(parsed);
    } catch (...) {
      return;
    }
  }

  while (body.size() < content_length) {
    const ssize_t n = ::recv(client_fd, buf, sizeof(buf), 0);
    if (n <= 0) {
      if (n < 0 && errno == EINTR) {
        continue;
      }
      return;
    }
    body.append(buf, static_cast<std::size_t>(n));
  }
  if (body.size() > content_length) {
    body.resize(content_length);
  }

  std::string path = target;
  std::string query;
  if (const auto qpos = target.find('?'); qpos != std::string::npos) {
    path.resize(qpos);
    query = target.substr(qpos + 1);
  }
  const auto user_it = headers.find("x-verified-user-id");
  const std::string user_id = user_it != headers.end() ? user_it->second : "";

  int status = 200;
  std::string content_type = "application/json";
  std::string resp_body;
  dispatch(method, path, query, user_id, body, status, content_type, resp_body);

  std::ostringstream out;
  out << "HTTP/1.1 " << status << ' ' << status_reason(status) << "\r\n"
      << "Content-Type: " << content_type << "\r\n"
      << "Content-Length: " << resp_body.size() << "\r\n"
      << "Connection: close\r\n\r\n"
      << resp_body;
  write_all_fd(client_fd, out.str());
}

void HttpServer::dispatch(
    const std::string& method,
    const std::string& path,
    const std::string& query,
    const std::string& user_id,
    const std::string& body,
    int& status_out,
    std::string& content_type_out,
    std::string& resp_body_out) {
  http_requests_total_.fetch_add(1, std::memory_order_relaxed);
  content_type_out = "application/json";

  try {
    if (method == "GET" && path == "/healthz") {
      const auto info = tickr::analytics::get_engine_info();
      Json::Value res(Json::objectValue);
      res["status"] = "ok";
      res["service"] = std::string(info.name);
      res["version"] = std::string(info.version);
      res["cpp_standard"] = std::string(info.cpp_standard);
      status_out = 200;
      resp_body_out = json_to_compact_string(res);
      return;
    }
    if (method == "GET" && path == "/readyz") {
      if (!coordinator_.check_ready()) {
        status_out = 503;
        resp_body_out = json_error("mongodb dependency not ready");
        return;
      }
      Json::Value res(Json::objectValue);
      res["status"] = "ready";
      status_out = 200;
      resp_body_out = json_to_compact_string(res);
      return;
    }
    if (method == "GET" && path == "/metrics") {
      status_out = 200;
      content_type_out = "text/plain; version=0.0.4";
      resp_body_out = format_prometheus_metrics();
      return;
    }

    if (method == "POST" && path == "/api/v1/analytics/indicators") {
      status_out = 200;
      resp_body_out = json_to_compact_string(coordinator_.compute_indicators(parse_json_body(body)));
      return;
    }
    if (method == "POST" && path == "/api/v1/analytics/risk") {
      status_out = 200;
      resp_body_out = json_to_compact_string(coordinator_.compute_risk_metrics(parse_json_body(body)));
      return;
    }
    if (method == "POST" && path == "/api/v1/analytics/regime") {
      status_out = 200;
      resp_body_out = json_to_compact_string(coordinator_.analyze_regime(parse_json_body(body)));
      return;
    }

    const std::int32_t limit = parse_limit_param(query);
    if (path == "/api/v1/analytics/strategies") {
      if (user_id.empty()) {
        status_out = 401;
        resp_body_out = json_error("unauthorized: missing verified user identity");
        return;
      }
      if (method == "POST") {
        status_out = 201;
        resp_body_out = json_to_compact_string(coordinator_.create_strategy(user_id, parse_json_body(body)));
        return;
      }
      if (method == "GET") {
        status_out = 200;
        resp_body_out = json_to_compact_string(coordinator_.list_strategies(user_id, limit));
        return;
      }
    }

    if (path == "/api/v1/analytics/backtests") {
      if (user_id.empty()) {
        status_out = 401;
        resp_body_out = json_error("unauthorized: missing verified user identity");
        return;
      }
      if (method == "POST") {
        status_out = 201;
        resp_body_out = json_to_compact_string(coordinator_.run_backtest(user_id, parse_json_body(body)));
        return;
      }
      if (method == "GET") {
        status_out = 200;
        resp_body_out = json_to_compact_string(coordinator_.list_backtests(user_id, limit));
        return;
      }
    }

    const std::string backtest_prefix = "/api/v1/analytics/backtests/";
    if (method == "GET" && path.rfind(backtest_prefix, 0) == 0 && path.size() > backtest_prefix.size()) {
      if (user_id.empty()) {
        status_out = 401;
        resp_body_out = json_error("unauthorized: missing verified user identity");
        return;
      }
      const std::string run_id = path.substr(backtest_prefix.size());
      status_out = 200;
      resp_body_out = json_to_compact_string(coordinator_.get_backtest(user_id, run_id));
      return;
    }

    if (path == "/api/v1/analytics/comparisons") {
      if (user_id.empty()) {
        status_out = 401;
        resp_body_out = json_error("unauthorized: missing verified user identity");
        return;
      }
      if (method == "POST") {
        status_out = 201;
        resp_body_out = json_to_compact_string(coordinator_.compare_strategies(user_id, parse_json_body(body)));
        return;
      }
      if (method == "GET") {
        status_out = 200;
        resp_body_out = json_to_compact_string(coordinator_.list_comparisons(user_id, limit));
        return;
      }
    }

    if (method == "GET" && path == "/api/v1/analytics/reports") {
      if (user_id.empty()) {
        status_out = 401;
        resp_body_out = json_error("unauthorized: missing verified user identity");
        return;
      }
      status_out = 200;
      resp_body_out = json_to_compact_string(coordinator_.list_reports(user_id, limit));
      return;
    }

    if (path == "/api/v1/analytics/scenarios") {
      if (user_id.empty()) {
        status_out = 401;
        resp_body_out = json_error("unauthorized: missing verified user identity");
        return;
      }
      if (method == "POST") {
        status_out = 201;
        resp_body_out = json_to_compact_string(coordinator_.create_scenario(user_id, parse_json_body(body)));
        return;
      }
      if (method == "GET") {
        status_out = 200;
        resp_body_out = json_to_compact_string(coordinator_.list_scenarios(user_id, limit));
        return;
      }
    }

    status_out = 404;
    resp_body_out = json_error("analytics route not found");
  } catch (const tickr::analytics::AnalyticsValidationError& ex) {
    http_errors_total_.fetch_add(1, std::memory_order_relaxed);
    status_out = 400;
    resp_body_out = json_error(ex.what());
  } catch (const tickr::analytics::AnalyticsNotFoundError& ex) {
    http_errors_total_.fetch_add(1, std::memory_order_relaxed);
    status_out = 404;
    resp_body_out = json_error(ex.what());
  } catch (const std::exception& ex) {
    http_errors_total_.fetch_add(1, std::memory_order_relaxed);
    status_out = 500;
    resp_body_out = json_error(ex.what());
  }
}

std::string HttpServer::format_prometheus_metrics() const {
  const auto tel = coordinator_.telemetry();
  std::ostringstream os;
  os << "# TYPE analytics_http_requests_total counter\n"
     << "analytics_http_requests_total " << http_requests_total_.load(std::memory_order_relaxed) << "\n"
     << "# TYPE analytics_http_errors_total counter\n"
     << "analytics_http_errors_total " << http_errors_total_.load(std::memory_order_relaxed) << "\n"
     << "# TYPE analytics_backtests_executed_total counter\n"
     << "analytics_backtests_executed_total " << tel.backtests_executed << "\n"
     << "# TYPE analytics_indicator_requests_total counter\n"
     << "analytics_indicator_requests_total " << tel.indicator_calls << "\n"
     << "# TYPE analytics_risk_requests_total counter\n"
     << "analytics_risk_requests_total " << tel.risk_calls << "\n"
     << "# TYPE analytics_comparisons_executed_total counter\n"
     << "analytics_comparisons_executed_total " << tel.comparisons_executed << "\n"
     << "# TYPE analytics_compute_duration_microseconds_total counter\n"
     << "analytics_compute_duration_microseconds_total " << tel.compute_duration_us_total << "\n";
  return os.str();
}

} // namespace tickr::transport

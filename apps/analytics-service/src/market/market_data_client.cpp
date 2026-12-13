#include "market/market_data_client.hpp"

#include <algorithm>
#include <cctype>
#include <cerrno>
#include <iterator>
#include <json/json.h>
#include <netdb.h>
#include <sstream>
#include <stdexcept>
#include <sys/socket.h>
#include <sys/time.h>
#include <unistd.h>

namespace tickr::market {

namespace {

constexpr std::int32_t kMaxPageSize = 1000;

std::pair<std::string, std::uint16_t> parse_http_host_port(std::string url) {
  const std::string pfx = "http://";
  if (url.rfind(pfx, 0) == 0) {
    url = url.substr(pfx.size());
  }
  const auto slash = url.find('/');
  if (slash != std::string::npos) {
    url.resize(slash);
  }
  std::string host = "127.0.0.1";
  std::uint16_t port = 8083;
  const auto colon = url.find(':');
  if (colon != std::string::npos) {
    host = url.substr(0, colon);
    port = static_cast<std::uint16_t>(std::stoi(url.substr(colon + 1)));
  } else if (!url.empty()) {
    host = url;
  }
  return {host, port};
}

void validate_market_token(std::string_view token, const char* field, bool allow_symbol_punct) {
  if (token.empty() || token.size() > 64) {
    throw std::invalid_argument(std::string(field) + " must be 1..64 characters");
  }
  if (token.find("..") != std::string_view::npos) {
    throw std::invalid_argument(std::string(field) + " contains invalid path sequence");
  }
  for (char raw : token) {
    const auto ch = static_cast<unsigned char>(raw);
    const bool ok = std::isalnum(ch) != 0 || (allow_symbol_punct && (ch == '.' || ch == '_' || ch == ':' || ch == '-'));
    if (!ok) {
      throw std::invalid_argument(std::string(field) + " contains invalid characters");
    }
  }
}

} // namespace

HttpMarketDataClient::HttpMarketDataClient(std::string base_url) {
  auto [h, p] = parse_http_host_port(std::move(base_url));
  host_ = std::move(h);
  port_ = p;
}

std::vector<Candle> HttpMarketDataClient::fetch_candles(
    const std::string& symbol,
    const std::string& interval,
    std::int32_t limit) {
  validate_market_token(symbol, "symbol", true);
  const std::string effective_interval = interval.empty() ? "1m" : interval;
  validate_market_token(effective_interval, "interval", false);
  const std::int32_t effective_limit = limit > 0 ? limit : 200;
  if (effective_limit > 5000) {
    throw std::invalid_argument("limit must not exceed 5000");
  }

  // market-data-api serves at most kMaxPageSize candles per request (newest first), so page backwards.
  std::vector<Candle> out;
  out.reserve(static_cast<std::size_t>(effective_limit));
  std::int32_t offset = 0;
  while (offset < effective_limit) {
    const std::int32_t page_limit = std::min(kMaxPageSize, effective_limit - offset);
    const auto page = fetch_page(symbol, effective_interval, page_limit, offset);
    // A candle opened between two requests shifts the window; keep only rows older than those collected.
    const std::string oldest = out.empty() ? std::string{} : out.back().timestamp;
    std::copy_if(page.begin(), page.end(), std::back_inserter(out),
                 [&oldest](const Candle& c) { return oldest.empty() || c.timestamp < oldest; });
    if (page.size() < static_cast<std::size_t>(page_limit)) {
      break;
    }
    offset += page_limit;
  }
  std::reverse(out.begin(), out.end());
  return out;
}

std::vector<Candle> HttpMarketDataClient::fetch_page(
    const std::string& symbol,
    const std::string& interval,
    std::int32_t limit,
    std::int32_t offset) const {
  struct addrinfo hints {};
  hints.ai_family = AF_UNSPEC;
  hints.ai_socktype = SOCK_STREAM;
  struct addrinfo* res = nullptr;
  const std::string port_str = std::to_string(port_);
  if (::getaddrinfo(host_.c_str(), port_str.c_str(), &hints, &res) != 0 || res == nullptr) {
    throw std::runtime_error("failed resolving market-data-api host: " + host_);
  }

  int fd = -1;
  for (struct addrinfo* p = res; p != nullptr; p = p->ai_next) {
    fd = ::socket(p->ai_family, p->ai_socktype, p->ai_protocol);
    if (fd < 0) {
      continue;
    }
    struct timeval tv {};
    tv.tv_sec = 5;
    ::setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &tv, sizeof(tv));
    ::setsockopt(fd, SOL_SOCKET, SO_SNDTIMEO, &tv, sizeof(tv));
    if (::connect(fd, p->ai_addr, p->ai_addrlen) == 0) {
      break;
    }
    ::close(fd);
    fd = -1;
  }
  ::freeaddrinfo(res);
  if (fd < 0) {
    throw std::runtime_error("market-data-api unreachable at " + host_ + ":" + port_str);
  }

  struct FdGuard {
    int fd;
    ~FdGuard() { if (fd >= 0) ::close(fd); }
  } guard{fd};

  std::ostringstream req;
  req << "GET /api/v1/market/candles/" << symbol
      << "?interval=" << interval
      << "&limit=" << limit
      << "&offset=" << offset
      // HTTP/1.0 keeps the server from using chunked transfer encoding, which this client does not decode.
      << " HTTP/1.0\r\n"
      << "Host: " << host_ << ":" << port_str << "\r\n"
      << "Connection: close\r\n\r\n";

  const std::string req_str = req.str();
  std::size_t off = 0;
  while (off < req_str.size()) {
    const ssize_t n = ::send(fd, req_str.data() + off, req_str.size() - off, MSG_NOSIGNAL);
    if (n <= 0) {
      if (errno == EINTR) continue;
      throw std::runtime_error("failed writing request to market-data-api");
    }
    off += static_cast<std::size_t>(n);
  }

  std::string raw_resp;
  char buf[4096];
  for (;;) {
    const ssize_t n = ::recv(fd, buf, sizeof(buf), 0);
    if (n == 0) break;
    if (n < 0) {
      if (errno == EINTR) continue;
      throw std::runtime_error("failed reading response from market-data-api");
    }
    raw_resp.append(buf, static_cast<std::size_t>(n));
  }

  const auto sep = raw_resp.find("\r\n\r\n");
  if (sep == std::string::npos) {
    throw std::runtime_error("malformed HTTP response from market-data-api");
  }
  const std::string status_line = raw_resp.substr(0, raw_resp.find("\r\n"));
  if (status_line.find(" 200") == std::string::npos) {
    throw std::runtime_error("market-data-api request failed: " + status_line);
  }
  const std::string body = raw_resp.substr(sep + 4);

  Json::Value root;
  Json::CharReaderBuilder builder;
  std::string errs;
  std::istringstream bss(body);
  if (!Json::parseFromStream(builder, bss, &root, &errs)) {
    throw std::runtime_error("invalid JSON from market-data-api: " + errs);
  }
  if (!root.isObject() || !root["candles"].isArray()) {
    throw std::runtime_error("market-data-api response missing candles array");
  }

  std::vector<Candle> out;
  out.reserve(root["candles"].size());
  for (const auto& c : root["candles"]) {
    Candle item;
    item.timestamp = c["timestamp"].asString();
    if (item.timestamp.empty()) {
      item.timestamp = c["open_time"].asString();
    }
    if (item.timestamp.empty()) {
      item.timestamp = c["bucket_start"].asString();
    }
    auto to_double = [](const Json::Value& v) -> double {
      if (v.isNumeric()) return v.asDouble();
      if (v.isString() && !v.asString().empty()) return std::stod(v.asString());
      return 0.0;
    };
    item.open = to_double(c["open"]);
    item.high = to_double(c["high"]);
    item.low = to_double(c["low"]);
    item.close = to_double(c["close"]);
    item.volume = c["volume"].asInt64();
    if (item.close > 0.0) {
      out.push_back(std::move(item));
    }
  }
  // Normalize to newest-first regardless of upstream ordering; fetch_candles reverses the result.
  if (out.size() >= 2 && out.front().timestamp < out.back().timestamp) {
    std::reverse(out.begin(), out.end());
  }
  return out;
}

} // namespace tickr::market

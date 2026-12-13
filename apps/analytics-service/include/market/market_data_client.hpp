#pragma once

#include "market/types.hpp"

#include <cstdint>
#include <string>
#include <vector>

namespace tickr::market {

class MarketDataSource {
 public:
  virtual ~MarketDataSource() = default;
  [[nodiscard]] virtual std::vector<Candle> fetch_candles(
      const std::string& symbol,
      const std::string& interval,
      std::int32_t limit) = 0;
};

class HttpMarketDataClient final : public MarketDataSource {
 public:
  explicit HttpMarketDataClient(std::string base_url);

  [[nodiscard]] std::vector<Candle> fetch_candles(
      const std::string& symbol,
      const std::string& interval = "1m",
      std::int32_t limit = 200) override;

 private:
  [[nodiscard]] std::vector<Candle> fetch_page(
      const std::string& symbol,
      const std::string& interval,
      std::int32_t limit,
      std::int32_t offset) const;

  std::string host_{"127.0.0.1"};
  std::uint16_t port_{8083};
};

} // namespace tickr::market

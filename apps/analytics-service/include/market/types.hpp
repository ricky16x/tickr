#pragma once

#include <cstdint>
#include <string>
#include <vector>

namespace tickr::market {

struct Candle {
  std::string timestamp;
  double open{0.0};
  double high{0.0};
  double low{0.0};
  double close{0.0};
  std::int64_t volume{0};
};

struct QuotePoint {
  std::string timestamp;
  double last_price{0.0};
  double bid_price{0.0};
  double ask_price{0.0};
  std::int64_t volume{0};
};

} // namespace tickr::market

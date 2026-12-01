#include "analytics/engine_info.hpp"

namespace tickr::analytics {

EngineInfo get_engine_info() noexcept {
  return EngineInfo{
      .name = "tickr-analytics-service",
      .version = "0.1.0",
      .cpp_standard = "C++20",
  };
}

} // namespace tickr::analytics

#pragma once

#include <string_view>

namespace tickr::analytics {

struct EngineInfo {
  std::string_view name;
  std::string_view version;
  std::string_view cpp_standard;
};

[[nodiscard]] EngineInfo get_engine_info() noexcept;

} // namespace tickr::analytics

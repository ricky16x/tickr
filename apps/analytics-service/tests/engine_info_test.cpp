#include "analytics/engine_info.hpp"

#include <gtest/gtest.h>

namespace {

TEST(EngineInfoTest, ReportsExpectedMetadata) {
  const auto info = tickr::analytics::get_engine_info();
  EXPECT_EQ(info.name, "tickr-analytics-service");
  EXPECT_EQ(info.version, "0.1.0");
  EXPECT_EQ(info.cpp_standard, "C++20");
}

} // namespace

cmake_minimum_required(VERSION 3.20)

project(
  tickr_analytics
  VERSION 0.1.0
  DESCRIPTION "TICKR C++20 Computational Analytics and Backtesting Service"
  LANGUAGES CXX
)

set(CMAKE_CXX_STANDARD 20)
set(CMAKE_CXX_STANDARD_REQUIRED ON)
set(CMAKE_CXX_EXTENSIONS OFF)
set(CMAKE_EXPORT_COMPILE_COMMANDS ON)

option(ENABLE_SANITIZERS "Enable AddressSanitizer and UndefinedBehaviorSanitizer" ON)
option(TICKR_BUILD_TESTS "Build analytics GoogleTest suite" ON)

find_package(OpenSSL REQUIRED)
find_package(Threads REQUIRED)
find_package(PkgConfig REQUIRED)
pkg_check_modules(JSONCPP REQUIRED IMPORTED_TARGET jsoncpp)

add_library(tickr_analytics_core STATIC
  src/analytics/engine_info.cpp
  src/analytics/analytics_service.cpp
  src/indicators/technical_indicators.cpp
  src/risk/risk_metrics.cpp
  src/backtesting/backtest_engine.cpp
  src/persistence/bson.cpp
  src/persistence/mongo_client.cpp
  src/market/market_data_client.cpp
  src/transport/http_server.cpp
)

target_include_directories(tickr_analytics_core
  PUBLIC
    ${CMAKE_CURRENT_SOURCE_DIR}/include
)

target_link_libraries(tickr_analytics_core
  PUBLIC
    OpenSSL::Crypto
    PkgConfig::JSONCPP
    Threads::Threads
)

target_compile_features(tickr_analytics_core PUBLIC cxx_std_20)
target_compile_options(tickr_analytics_core PRIVATE
  -Wall
  -Wextra
  -Wpedantic
  -Wconversion
  -Wsign-conversion
)

if(ENABLE_SANITIZERS AND CMAKE_CXX_COMPILER_ID MATCHES "GNU|Clang")
  target_compile_options(tickr_analytics_core PUBLIC -fsanitize=address,undefined -fno-omit-frame-pointer)
  target_link_options(tickr_analytics_core PUBLIC -fsanitize=address,undefined)
endif()

add_executable(analytics_service
  src/transport/main.cpp
)

target_link_libraries(analytics_service
  PRIVATE
    tickr_analytics_core
)

target_compile_options(analytics_service PRIVATE
  -Wall
  -Wextra
  -Wpedantic
)

if(TICKR_BUILD_TESTS)
  enable_testing()
  find_package(GTest REQUIRED)
  include(GoogleTest)

  add_executable(analytics_tests
    tests/engine_info_test.cpp
    tests/indicators_risk_test.cpp
    tests/backtesting_test.cpp
    tests/mongo_bson_test.cpp
    tests/analytics_service_http_test.cpp
  )
  target_link_libraries(analytics_tests
    PRIVATE
      tickr_analytics_core
      GTest::gtest_main
  )
  target_compile_options(analytics_tests PRIVATE
    -Wall
    -Wextra
    -Wpedantic
  )
  gtest_discover_tests(analytics_tests)
endif()

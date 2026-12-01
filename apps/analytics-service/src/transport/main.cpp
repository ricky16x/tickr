#include "analytics/engine_info.hpp"

#include <iostream>

int main() {
  const auto info = tickr::analytics::get_engine_info();
  std::cout << "{\"service\":\"" << info.name
            << "\",\"version\":\"" << info.version
            << "\",\"standard\":\"" << info.cpp_standard
            << "\",\"status\":\"initialized\"}\n";
  return 0;
}

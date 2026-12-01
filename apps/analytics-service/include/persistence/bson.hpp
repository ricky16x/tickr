#pragma once

#include <chrono>
#include <cstdint>
#include <json/json.h>
#include <memory>
#include <span>
#include <string>
#include <string_view>
#include <utility>
#include <variant>
#include <vector>

namespace tickr::persistence {

struct BsonDocument;
struct BsonArray;

struct BsonUtcDate {
  std::int64_t millis_since_epoch{0};

  [[nodiscard]] static BsonUtcDate now() noexcept {
    const auto ms = std::chrono::duration_cast<std::chrono::milliseconds>(
        std::chrono::system_clock::now().time_since_epoch());
    return BsonUtcDate{ms.count()};
  }
};

struct BsonNull {};

struct BsonBinary {
  std::uint8_t subtype{0};
  std::vector<std::uint8_t> bytes;
};

struct BsonObjectId {
  std::vector<std::uint8_t> bytes; // 12 bytes
};

struct BsonValue {
  using Variant = std::variant<
      BsonNull,
      bool,
      std::int32_t,
      std::int64_t,
      double,
      std::string,
      BsonUtcDate,
      BsonBinary,
      BsonObjectId,
      std::shared_ptr<BsonDocument>,
      std::shared_ptr<BsonArray>>;

  Variant data{BsonNull{}};

  BsonValue() = default;
  explicit BsonValue(bool v) : data(v) {}
  explicit BsonValue(std::int32_t v) : data(v) {}
  explicit BsonValue(std::int64_t v) : data(v) {}
  explicit BsonValue(double v) : data(v) {}
  explicit BsonValue(std::string v) : data(std::move(v)) {}
  explicit BsonValue(const char* v) : data(std::string(v ? v : "")) {}
  explicit BsonValue(BsonUtcDate v) : data(v) {}
  explicit BsonValue(BsonBinary v) : data(std::move(v)) {}
  explicit BsonValue(BsonObjectId v) : data(std::move(v)) {}
  explicit BsonValue(std::shared_ptr<BsonDocument> v) : data(std::move(v)) {}
  explicit BsonValue(std::shared_ptr<BsonArray> v) : data(std::move(v)) {}

  [[nodiscard]] bool is_null() const noexcept { return std::holds_alternative<BsonNull>(data); }
  [[nodiscard]] std::string as_string(std::string_view fallback = "") const;
  [[nodiscard]] std::int64_t as_int64(std::int64_t fallback = 0) const noexcept;
  [[nodiscard]] double as_double(double fallback = 0.0) const noexcept;
  [[nodiscard]] bool as_bool(bool fallback = false) const noexcept;
  [[nodiscard]] const BsonDocument* as_doc() const noexcept;
  [[nodiscard]] const BsonArray* as_array() const noexcept;
  [[nodiscard]] const BsonBinary* as_binary() const noexcept;
};

struct BsonDocument {
  std::vector<std::pair<std::string, BsonValue>> fields;

  BsonDocument& add(std::string key, BsonValue value) {
    fields.emplace_back(std::move(key), std::move(value));
    return *this;
  }

  [[nodiscard]] const BsonValue* find(std::string_view key) const noexcept;
  [[nodiscard]] std::vector<std::uint8_t> encode() const;
  [[nodiscard]] static BsonDocument decode(std::span<const std::uint8_t> bytes);
  [[nodiscard]] Json::Value to_json() const;
};

struct BsonArray {
  std::vector<BsonValue> items;

  BsonArray& push(BsonValue value) {
    items.emplace_back(std::move(value));
    return *this;
  }

  [[nodiscard]] Json::Value to_json() const;
};

} // namespace tickr::persistence

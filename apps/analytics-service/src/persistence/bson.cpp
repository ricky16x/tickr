#include "persistence/bson.hpp"

#include <cmath>
#include <cstring>
#include <iomanip>
#include <limits>
#include <sstream>
#include <stdexcept>

namespace tickr::persistence {

namespace {

void append_u32_le(std::vector<std::uint8_t>& buf, std::uint32_t v) {
  buf.push_back(static_cast<std::uint8_t>(v & 0xFFU));
  buf.push_back(static_cast<std::uint8_t>((v >> 8U) & 0xFFU));
  buf.push_back(static_cast<std::uint8_t>((v >> 16U) & 0xFFU));
  buf.push_back(static_cast<std::uint8_t>((v >> 24U) & 0xFFU));
}

void append_u64_le(std::vector<std::uint8_t>& buf, std::uint64_t v) {
  for (unsigned i = 0; i < 8U; ++i) {
    buf.push_back(static_cast<std::uint8_t>((v >> (i * 8U)) & 0xFFU));
  }
}

void write_i32_le_at(std::vector<std::uint8_t>& buf, std::size_t pos, std::int32_t val) {
  const auto u = static_cast<std::uint32_t>(val);
  buf[pos] = static_cast<std::uint8_t>(u & 0xFFU);
  buf[pos + 1] = static_cast<std::uint8_t>((u >> 8U) & 0xFFU);
  buf[pos + 2] = static_cast<std::uint8_t>((u >> 16U) & 0xFFU);
  buf[pos + 3] = static_cast<std::uint8_t>((u >> 24U) & 0xFFU);
}

[[nodiscard]] std::int32_t read_i32_le(std::span<const std::uint8_t> buf, std::size_t& off) {
  if (off + 4 > buf.size()) {
    throw std::runtime_error("unexpected end of BSON reading int32");
  }
  const std::uint32_t u =
      static_cast<std::uint32_t>(buf[off]) |
      (static_cast<std::uint32_t>(buf[off + 1]) << 8U) |
      (static_cast<std::uint32_t>(buf[off + 2]) << 16U) |
      (static_cast<std::uint32_t>(buf[off + 3]) << 24U);
  off += 4;
  return static_cast<std::int32_t>(u);
}

[[nodiscard]] std::int64_t read_i64_le(std::span<const std::uint8_t> buf, std::size_t& off) {
  if (off + 8 > buf.size()) {
    throw std::runtime_error("unexpected end of BSON reading int64");
  }
  std::uint64_t u = 0;
  for (unsigned i = 0; i < 8U; ++i) {
    u |= static_cast<std::uint64_t>(buf[off + i]) << (i * 8U);
  }
  off += 8;
  return static_cast<std::int64_t>(u);
}

[[nodiscard]] std::string read_cstring(std::span<const std::uint8_t> buf, std::size_t& off) {
  const std::size_t start = off;
  while (off < buf.size() && buf[off] != 0) {
    ++off;
  }
  if (off >= buf.size()) {
    throw std::runtime_error("unterminated BSON cstring");
  }
  std::string out(reinterpret_cast<const char*>(buf.data() + start), off - start);
  ++off; // consume trailing '\0'
  return out;
}

void encode_element(std::vector<std::uint8_t>& out, std::string_view key, const BsonValue& val) {
  auto append_cstring = [&](std::string_view s) {
    out.insert(out.end(), s.begin(), s.end());
    out.push_back(0x00);
  };

  std::visit([&](const auto& v) {
    using T = std::decay_t<decltype(v)>;
    if constexpr (std::is_same_v<T, BsonNull>) {
      out.push_back(0x0A);
      append_cstring(key);
    } else if constexpr (std::is_same_v<T, bool>) {
      out.push_back(0x08);
      append_cstring(key);
      out.push_back(v ? 0x01 : 0x00);
    } else if constexpr (std::is_same_v<T, std::int32_t>) {
      out.push_back(0x10);
      append_cstring(key);
      append_u32_le(out, static_cast<std::uint32_t>(v));
    } else if constexpr (std::is_same_v<T, std::int64_t>) {
      out.push_back(0x12);
      append_cstring(key);
      append_u64_le(out, static_cast<std::uint64_t>(v));
    } else if constexpr (std::is_same_v<T, double>) {
      out.push_back(0x01);
      append_cstring(key);
      std::uint64_t bits = 0;
      std::memcpy(&bits, &v, sizeof(bits));
      append_u64_le(out, bits);
    } else if constexpr (std::is_same_v<T, std::string>) {
      out.push_back(0x02);
      append_cstring(key);
      append_u32_le(out, static_cast<std::uint32_t>(v.size() + 1));
      out.insert(out.end(), v.begin(), v.end());
      out.push_back(0x00);
    } else if constexpr (std::is_same_v<T, BsonUtcDate>) {
      out.push_back(0x09);
      append_cstring(key);
      append_u64_le(out, static_cast<std::uint64_t>(v.millis_since_epoch));
    } else if constexpr (std::is_same_v<T, BsonBinary>) {
      out.push_back(0x05);
      append_cstring(key);
      append_u32_le(out, static_cast<std::uint32_t>(v.bytes.size()));
      out.push_back(v.subtype);
      out.insert(out.end(), v.bytes.begin(), v.bytes.end());
    } else if constexpr (std::is_same_v<T, BsonObjectId>) {
      out.push_back(0x07);
      append_cstring(key);
      for (std::size_t i = 0; i < 12; ++i) {
        out.push_back(i < v.bytes.size() ? v.bytes[i] : 0);
      }
    } else if constexpr (std::is_same_v<T, std::shared_ptr<BsonDocument>>) {
      if (!v) {
        out.push_back(0x0A);
        append_cstring(key);
        return;
      }
      out.push_back(0x03);
      append_cstring(key);
      const auto nested = v->encode();
      out.insert(out.end(), nested.begin(), nested.end());
    } else if constexpr (std::is_same_v<T, std::shared_ptr<BsonArray>>) {
      if (!v) {
        out.push_back(0x0A);
        append_cstring(key);
        return;
      }
      out.push_back(0x04);
      append_cstring(key);
      BsonDocument arr_doc;
      arr_doc.fields.reserve(v->items.size());
      for (std::size_t i = 0; i < v->items.size(); ++i) {
        arr_doc.fields.emplace_back(std::to_string(i), v->items[i]);
      }
      const auto nested = arr_doc.encode();
      out.insert(out.end(), nested.begin(), nested.end());
    }
  }, val.data);
}

[[nodiscard]] Json::Value value_to_json(const BsonValue& val) {
  return std::visit([](const auto& v) -> Json::Value {
    using T = std::decay_t<decltype(v)>;
    if constexpr (std::is_same_v<T, BsonNull>) {
      return Json::Value(Json::nullValue);
    } else if constexpr (std::is_same_v<T, bool>) {
      return Json::Value(v);
    } else if constexpr (std::is_same_v<T, std::int32_t>) {
      return Json::Value(static_cast<Json::Int>(v));
    } else if constexpr (std::is_same_v<T, std::int64_t>) {
      return Json::Value(static_cast<Json::Int64>(v));
    } else if constexpr (std::is_same_v<T, double>) {
      return Json::Value(v);
    } else if constexpr (std::is_same_v<T, std::string>) {
      return Json::Value(v);
    } else if constexpr (std::is_same_v<T, BsonUtcDate>) {
      std::int64_t secs = v.millis_since_epoch / 1000;
      if (v.millis_since_epoch < 0 && (v.millis_since_epoch % 1000) != 0) {
        --secs;
      }
      // Clamp to safe UTC timestamp bounds [year 0000 .. year 9999] before gmtime_r.
      constexpr std::int64_t kMinSec = -62167219200LL;
      constexpr std::int64_t kMaxSec = 253402300799LL;
      if (secs < kMinSec || secs > kMaxSec ||
          secs < static_cast<std::int64_t>(std::numeric_limits<std::time_t>::min()) ||
          secs > static_cast<std::int64_t>(std::numeric_limits<std::time_t>::max())) {
        return Json::Value(std::to_string(v.millis_since_epoch));
      }
      const std::time_t tt = static_cast<std::time_t>(secs);
      std::tm tm_utc{};
      if (gmtime_r(&tt, &tm_utc) == nullptr) {
        return Json::Value(std::to_string(v.millis_since_epoch));
      }
      std::ostringstream oss;
      oss << std::put_time(&tm_utc, "%Y-%m-%dT%H:%M:%SZ");
      return Json::Value(oss.str());
    } else if constexpr (std::is_same_v<T, BsonObjectId>) {
      std::ostringstream oss;
      oss << std::hex << std::setfill('0');
      for (std::uint8_t b : v.bytes) {
        oss << std::setw(2) << static_cast<unsigned>(b);
      }
      return Json::Value(oss.str());
    } else if constexpr (std::is_same_v<T, std::shared_ptr<BsonDocument>>) {
      return v ? v->to_json() : Json::Value(Json::objectValue);
    } else if constexpr (std::is_same_v<T, std::shared_ptr<BsonArray>>) {
      return v ? v->to_json() : Json::Value(Json::arrayValue);
    } else {
      return Json::Value(Json::nullValue);
    }
  }, val.data);
}

} // namespace

std::string BsonValue::as_string(std::string_view fallback) const {
  if (const auto* s = std::get_if<std::string>(&data)) {
    return *s;
  }
  return std::string(fallback);
}

std::int64_t BsonValue::as_int64(std::int64_t fallback) const noexcept {
  if (const auto* i32 = std::get_if<std::int32_t>(&data)) {
    return static_cast<std::int64_t>(*i32);
  }
  if (const auto* i64 = std::get_if<std::int64_t>(&data)) {
    return *i64;
  }
  if (const auto* d = std::get_if<double>(&data)) {
    if (!std::isfinite(*d) || *d < -9223372036854775808.0 || *d >= 9223372036854775808.0) {
      return fallback;
    }
    return static_cast<std::int64_t>(*d);
  }
  return fallback;
}

double BsonValue::as_double(double fallback) const noexcept {
  if (const auto* d = std::get_if<double>(&data)) {
    return *d;
  }
  if (const auto* i32 = std::get_if<std::int32_t>(&data)) {
    return static_cast<double>(*i32);
  }
  if (const auto* i64 = std::get_if<std::int64_t>(&data)) {
    return static_cast<double>(*i64);
  }
  return fallback;
}

bool BsonValue::as_bool(bool fallback) const noexcept {
  if (const auto* b = std::get_if<bool>(&data)) {
    return *b;
  }
  return fallback;
}

const BsonDocument* BsonValue::as_doc() const noexcept {
  if (const auto* ptr = std::get_if<std::shared_ptr<BsonDocument>>(&data)) {
    return ptr->get();
  }
  return nullptr;
}

const BsonArray* BsonValue::as_array() const noexcept {
  if (const auto* ptr = std::get_if<std::shared_ptr<BsonArray>>(&data)) {
    return ptr->get();
  }
  return nullptr;
}

const BsonBinary* BsonValue::as_binary() const noexcept {
  return std::get_if<BsonBinary>(&data);
}

const BsonValue* BsonDocument::find(std::string_view key) const noexcept {
  for (const auto& [k, v] : fields) {
    if (k == key) {
      return &v;
    }
  }
  return nullptr;
}

std::vector<std::uint8_t> BsonDocument::encode() const {
  std::vector<std::uint8_t> buf;
  buf.resize(4, 0); // reserve int32 total size header
  for (const auto& [k, v] : fields) {
    encode_element(buf, k, v);
  }
  buf.push_back(0x00); // document terminator
  write_i32_le_at(buf, 0, static_cast<std::int32_t>(buf.size()));
  return buf;
}

BsonDocument BsonDocument::decode(std::span<const std::uint8_t> bytes) {
  std::size_t off = 0;
  const std::int32_t doc_len = read_i32_le(bytes, off);
  if (doc_len < 5 || static_cast<std::size_t>(doc_len) > bytes.size()) {
    throw std::runtime_error("invalid BSON document length");
  }
  const std::size_t doc_end = static_cast<std::size_t>(doc_len);
  BsonDocument doc;

  while (off < doc_end - 1) {
    const std::uint8_t elem_type = bytes[off++];
    if (elem_type == 0x00) {
      break;
    }
    std::string key = read_cstring(bytes, off);
    switch (elem_type) {
      case 0x01: { // double
        const std::int64_t raw = read_i64_le(bytes, off);
        double d = 0.0;
        std::memcpy(&d, &raw, sizeof(d));
        doc.add(std::move(key), BsonValue(d));
        break;
      }
      case 0x02: { // UTF-8 string
        const std::int32_t str_len = read_i32_le(bytes, off);
        if (str_len < 1 || off + static_cast<std::size_t>(str_len) > doc_end) {
          throw std::runtime_error("invalid BSON string length");
        }
        std::string s(reinterpret_cast<const char*>(bytes.data() + off), static_cast<std::size_t>(str_len - 1));
        off += static_cast<std::size_t>(str_len);
        doc.add(std::move(key), BsonValue(std::move(s)));
        break;
      }
      case 0x03: { // embedded doc
        if (off + 4 > doc_end) {
          throw std::runtime_error("truncated nested BSON document");
        }
        std::size_t peek = off;
        const std::int32_t sub_len = read_i32_le(bytes, peek);
        if (sub_len < 5 || off + static_cast<std::size_t>(sub_len) > doc_end) {
          throw std::runtime_error("invalid nested BSON document length");
        }
        auto sub = std::make_shared<BsonDocument>(
            BsonDocument::decode(bytes.subspan(off, static_cast<std::size_t>(sub_len))));
        off += static_cast<std::size_t>(sub_len);
        doc.add(std::move(key), BsonValue(std::move(sub)));
        break;
      }
      case 0x04: { // array
        if (off + 4 > doc_end) {
          throw std::runtime_error("truncated BSON array");
        }
        std::size_t peek = off;
        const std::int32_t sub_len = read_i32_le(bytes, peek);
        if (sub_len < 5 || off + static_cast<std::size_t>(sub_len) > doc_end) {
          throw std::runtime_error("invalid BSON array length");
        }
        auto sub_doc = BsonDocument::decode(bytes.subspan(off, static_cast<std::size_t>(sub_len)));
        off += static_cast<std::size_t>(sub_len);
        auto arr = std::make_shared<BsonArray>();
        arr->items.reserve(sub_doc.fields.size());
        for (auto& [unused_idx, item] : sub_doc.fields) {
          (void)unused_idx;
          arr->items.push_back(std::move(item));
        }
        doc.add(std::move(key), BsonValue(std::move(arr)));
        break;
      }
      case 0x05: { // binary
        const std::int32_t bin_len = read_i32_le(bytes, off);
        if (bin_len < 0 || off + 1 + static_cast<std::size_t>(bin_len) > doc_end) {
          throw std::runtime_error("invalid BSON binary length");
        }
        BsonBinary bin;
        bin.subtype = bytes[off++];
        bin.bytes.assign(bytes.begin() + static_cast<std::ptrdiff_t>(off),
                         bytes.begin() + static_cast<std::ptrdiff_t>(off + static_cast<std::size_t>(bin_len)));
        off += static_cast<std::size_t>(bin_len);
        doc.add(std::move(key), BsonValue(std::move(bin)));
        break;
      }
      case 0x07: { // ObjectId
        if (off + 12 > doc_end) {
          throw std::runtime_error("truncated BSON ObjectId");
        }
        BsonObjectId oid;
        oid.bytes.assign(bytes.begin() + static_cast<std::ptrdiff_t>(off),
                         bytes.begin() + static_cast<std::ptrdiff_t>(off + 12));
        off += 12;
        doc.add(std::move(key), BsonValue(std::move(oid)));
        break;
      }
      case 0x08: { // bool
        if (off >= doc_end) {
          throw std::runtime_error("truncated BSON bool");
        }
        const bool b = (bytes[off++] != 0);
        doc.add(std::move(key), BsonValue(b));
        break;
      }
      case 0x09: { // UTC datetime
        const std::int64_t ms = read_i64_le(bytes, off);
        doc.add(std::move(key), BsonValue(BsonUtcDate{ms}));
        break;
      }
      case 0x0A: // null
        doc.add(std::move(key), BsonValue{});
        break;
      case 0x10: { // int32
        const std::int32_t i = read_i32_le(bytes, off);
        doc.add(std::move(key), BsonValue(i));
        break;
      }
      case 0x12: { // int64
        const std::int64_t i = read_i64_le(bytes, off);
        doc.add(std::move(key), BsonValue(i));
        break;
      }
      case 0x11: { // timestamp (8 bytes)
        const std::int64_t ts = read_i64_le(bytes, off);
        doc.add(std::move(key), BsonValue(ts));
        break;
      }
      default:
        throw std::runtime_error("unsupported BSON element type");
    }
  }
  return doc;
}

Json::Value BsonDocument::to_json() const {
  Json::Value obj(Json::objectValue);
  for (const auto& [k, v] : fields) {
    if (k == "_id") {
      continue;
    }
    obj[k] = value_to_json(v);
  }
  return obj;
}

Json::Value BsonArray::to_json() const {
  Json::Value arr(Json::arrayValue);
  for (const auto& item : items) {
    arr.append(value_to_json(item));
  }
  return arr;
}

} // namespace tickr::persistence

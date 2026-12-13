#include "persistence/mongo_client.hpp"

#include <arpa/inet.h>
#include <cctype>
#include <cerrno>
#include <cstring>
#include <limits>
#include <netdb.h>
#include <openssl/evp.h>
#include <openssl/hmac.h>
#include <openssl/rand.h>
#include <openssl/sha.h>
#include <sstream>
#include <stdexcept>
#include <sys/socket.h>
#include <sys/time.h>
#include <unistd.h>

namespace tickr::persistence {

namespace {

[[nodiscard]] std::string base64_encode(const std::uint8_t* data, std::size_t len) {
  std::string out(((len + 2U) / 3U) * 4U, '\0');
  const int written = EVP_EncodeBlock(reinterpret_cast<unsigned char*>(out.data()), data, static_cast<int>(len));
  if (written < 0) {
    throw std::runtime_error("base64 encode failed");
  }
  out.resize(static_cast<std::size_t>(written));
  return out;
}

[[nodiscard]] std::vector<std::uint8_t> base64_decode(const std::string& in) {
  if (in.empty()) {
    return {};
  }
  if (in.size() % 4U != 0U || in.size() > static_cast<std::size_t>(std::numeric_limits<int>::max())) {
    throw std::runtime_error("base64 decode failed: invalid length");
  }
  std::size_t pad = 0;
  if (in.back() == '=') {
    pad++;
    if (in.size() >= 2U && in[in.size() - 2U] == '=') {
      pad++;
    }
  }
  if (pad > 2U) {
    throw std::runtime_error("base64 decode failed: invalid padding");
  }
  const std::size_t body_len = in.size() - pad;
  for (std::size_t i = 0; i < body_len; ++i) {
    const unsigned char ch = static_cast<unsigned char>(in[i]);
    const bool valid = std::isalnum(ch) != 0 || ch == '+' || ch == '/';
    if (!valid) {
      throw std::runtime_error("base64 decode failed: invalid character");
    }
  }

  std::vector<std::uint8_t> out((in.size() * 3U) / 4U + 4U);
  const int n = EVP_DecodeBlock(out.data(), reinterpret_cast<const unsigned char*>(in.data()), static_cast<int>(in.size()));
  if (n < 0) {
    throw std::runtime_error("base64 decode failed");
  }
  const std::size_t actual = static_cast<std::size_t>(n);
  if (actual < pad) {
    throw std::runtime_error("base64 decode failed: padding underflow");
  }
  out.resize(actual - pad);
  return out;
}

[[nodiscard]] std::vector<std::uint8_t> hmac_sha256(std::span<const std::uint8_t> key, std::span<const std::uint8_t> msg) {
  std::vector<std::uint8_t> digest(EVP_MAX_MD_SIZE);
  unsigned int out_len = 0;
  if (HMAC(EVP_sha256(),
           key.data(),
           static_cast<int>(key.size()),
           msg.data(),
           msg.size(),
           digest.data(),
           &out_len) == nullptr) {
    throw std::runtime_error("HMAC-SHA256 failed");
  }
  digest.resize(out_len);
  return digest;
}

[[nodiscard]] std::vector<std::uint8_t> sha256_bytes(std::span<const std::uint8_t> in) {
  std::vector<std::uint8_t> digest(SHA256_DIGEST_LENGTH);
  if (SHA256(in.data(), in.size(), digest.data()) == nullptr) {
    throw std::runtime_error("SHA256 failed");
  }
  return digest;
}

[[nodiscard]] std::vector<std::uint8_t> pbkdf2_sha256(
    const std::string& password,
    std::span<const std::uint8_t> salt,
    int iterations) {
  std::vector<std::uint8_t> out(SHA256_DIGEST_LENGTH);
  if (PKCS5_PBKDF2_HMAC(password.data(),
                        static_cast<int>(password.size()),
                        salt.data(),
                        static_cast<int>(salt.size()),
                        iterations,
                        EVP_sha256(),
                        static_cast<int>(out.size()),
                        out.data()) != 1) {
    throw std::runtime_error("PKCS5_PBKDF2_HMAC failed");
  }
  return out;
}

[[nodiscard]] std::string scram_escape_user(const std::string& user) {
  std::string out;
  out.reserve(user.size());
  for (char c : user) {
    if (c == '=') {
      out += "=3D";
    } else if (c == ',') {
      out += "=2C";
    } else {
      out.push_back(c);
    }
  }
  return out;
}

[[nodiscard]] std::string extract_scram_field(const std::string& msg, const std::string& key_prefix) {
  std::istringstream iss(msg);
  std::string part;
  while (std::getline(iss, part, ',')) {
    if (part.rfind(key_prefix, 0) == 0) {
      return part.substr(key_prefix.size());
    }
  }
  return "";
}

void write_all(int fd, std::span<const std::uint8_t> buf) {
  std::size_t sent = 0;
  while (sent < buf.size()) {
    const ssize_t n = ::send(fd, buf.data() + sent, buf.size() - sent, MSG_NOSIGNAL);
    if (n <= 0) {
      if (errno == EINTR) {
        continue;
      }
      throw std::runtime_error("socket send to MongoDB failed");
    }
    sent += static_cast<std::size_t>(n);
  }
}

void read_exact(int fd, std::span<std::uint8_t> buf) {
  std::size_t got = 0;
  while (got < buf.size()) {
    const ssize_t n = ::recv(fd, buf.data() + got, buf.size() - got, 0);
    if (n <= 0) {
      if (n < 0 && errno == EINTR) {
        continue;
      }
      throw std::runtime_error("socket recv from MongoDB failed or EOF");
    }
    got += static_cast<std::size_t>(n);
  }
}

void push_i32_le(std::vector<std::uint8_t>& out, std::int32_t v) {
  const auto u = static_cast<std::uint32_t>(v);
  out.push_back(static_cast<std::uint8_t>(u & 0xFFU));
  out.push_back(static_cast<std::uint8_t>((u >> 8U) & 0xFFU));
  out.push_back(static_cast<std::uint8_t>((u >> 16U) & 0xFFU));
  out.push_back(static_cast<std::uint8_t>((u >> 24U) & 0xFFU));
}

[[nodiscard]] std::int32_t get_i32_le(const std::uint8_t* p) noexcept {
  const std::uint32_t u =
      static_cast<std::uint32_t>(p[0]) |
      (static_cast<std::uint32_t>(p[1]) << 8U) |
      (static_cast<std::uint32_t>(p[2]) << 16U) |
      (static_cast<std::uint32_t>(p[3]) << 24U);
  return static_cast<std::int32_t>(u);
}

[[nodiscard]] std::shared_ptr<BsonDocument> json_to_bson_doc(const Json::Value& obj) {
  auto doc = std::make_shared<BsonDocument>();
  if (!obj.isObject()) {
    return doc;
  }
  for (const auto& name : obj.getMemberNames()) {
    const auto& v = obj[name];
    if (v.isNull()) {
      doc->add(name, BsonValue{});
    } else if (v.isBool()) {
      doc->add(name, BsonValue(v.asBool()));
    } else if (v.isInt()) {
      doc->add(name, BsonValue(static_cast<std::int32_t>(v.asInt())));
    } else if (v.isInt64()) {
      doc->add(name, BsonValue(static_cast<std::int64_t>(v.asInt64())));
    } else if (v.isNumeric()) {
      doc->add(name, BsonValue(v.asDouble()));
    } else if (v.isString()) {
      doc->add(name, BsonValue(v.asString()));
    } else if (v.isObject()) {
      doc->add(name, BsonValue(json_to_bson_doc(v)));
    } else if (v.isArray()) {
      auto arr = std::make_shared<BsonArray>();
      for (const auto& item : v) {
        if (item.isObject()) {
          arr->push(BsonValue(json_to_bson_doc(item)));
        } else if (item.isString()) {
          arr->push(BsonValue(item.asString()));
        } else if (item.isNumeric()) {
          arr->push(BsonValue(item.asDouble()));
        }
      }
      doc->add(name, BsonValue(std::move(arr)));
    }
  }
  return doc;
}

} // namespace

MongoUriConfig parse_mongo_uri(const std::string& uri, const std::string& db_name) {
  MongoUriConfig cfg;
  if (!db_name.empty()) {
    cfg.database = db_name;
  }
  std::string rest = uri;
  const std::string prefix = "mongodb://";
  if (rest.rfind(prefix, 0) == 0) {
    rest = rest.substr(prefix.size());
  }

  const auto q_pos = rest.find('?');
  if (q_pos != std::string::npos) {
    const std::string query = rest.substr(q_pos + 1);
    rest.resize(q_pos);
    std::istringstream qss(query);
    std::string kv;
    while (std::getline(qss, kv, '&')) {
      if (kv.rfind("authSource=", 0) == 0) {
        cfg.auth_source = kv.substr(std::string("authSource=").size());
      }
    }
  }

  const auto slash_pos = rest.find('/');
  if (slash_pos != std::string::npos) {
    const std::string path_db = rest.substr(slash_pos + 1);
    if (!path_db.empty() && db_name.empty()) {
      cfg.database = path_db;
    }
    rest.resize(slash_pos);
  }

  const auto at_pos = rest.find('@');
  if (at_pos != std::string::npos) {
    const std::string creds = rest.substr(0, at_pos);
    rest = rest.substr(at_pos + 1);
    const auto colon_pos = creds.find(':');
    if (colon_pos != std::string::npos) {
      cfg.username = creds.substr(0, colon_pos);
      cfg.password = creds.substr(colon_pos + 1);
    } else {
      cfg.username = creds;
    }
  }

  if (!rest.empty()) {
    const auto host_colon = rest.find(':');
    if (host_colon != std::string::npos) {
      cfg.host = rest.substr(0, host_colon);
      const int p = std::stoi(rest.substr(host_colon + 1));
      if (p > 0 && p <= 65535) {
        cfg.port = static_cast<std::uint16_t>(p);
      }
    } else {
      cfg.host = rest;
    }
  }
  return cfg;
}

MongoClient::MongoClient(const std::string& uri, const std::string& db_name)
    : cfg_(parse_mongo_uri(uri, db_name)) {}

MongoClient::~MongoClient() {
  std::lock_guard<std::mutex> lock(mu_);
  disconnect_locked();
}

void MongoClient::disconnect_locked() noexcept {
  if (sock_fd_ >= 0) {
    ::close(sock_fd_);
    sock_fd_ = -1;
  }
}

void MongoClient::ensure_connected_locked() {
  if (sock_fd_ >= 0) {
    return;
  }

  struct addrinfo hints {};
  hints.ai_family = AF_UNSPEC;
  hints.ai_socktype = SOCK_STREAM;
  struct addrinfo* res = nullptr;
  const std::string port_str = std::to_string(cfg_.port);
  const int gai = ::getaddrinfo(cfg_.host.c_str(), port_str.c_str(), &hints, &res);
  if (gai != 0 || res == nullptr) {
    throw std::runtime_error(std::string("MongoDB DNS resolve failed: ") + gai_strerror(gai));
  }

  int fd = -1;
  for (struct addrinfo* p = res; p != nullptr; p = p->ai_next) {
    fd = ::socket(p->ai_family, p->ai_socktype, p->ai_protocol);
    if (fd < 0) {
      continue;
    }
    struct timeval tv {};
    tv.tv_sec = 5;
    tv.tv_usec = 0;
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
    throw std::runtime_error("failed connecting TCP socket to MongoDB at " + cfg_.host + ":" + port_str);
  }
  sock_fd_ = fd;

  if (!cfg_.username.empty()) {
    try {
      authenticate_scram_sha256_locked();
    } catch (...) {
      disconnect_locked();
      throw;
    }
  }
}

BsonDocument MongoClient::send_op_msg_locked(const BsonDocument& cmd) {
  const auto body = cmd.encode();
  const std::int32_t msg_len = 16 + 4 + 1 + static_cast<std::int32_t>(body.size());
  const std::int32_t req_id = next_req_id_++;

  std::vector<std::uint8_t> pkt;
  pkt.reserve(static_cast<std::size_t>(msg_len));
  push_i32_le(pkt, msg_len);
  push_i32_le(pkt, req_id);
  push_i32_le(pkt, 0);    // responseTo
  push_i32_le(pkt, 2013); // OP_MSG
  push_i32_le(pkt, 0);    // flagBits
  pkt.push_back(0);       // section kind 0
  pkt.insert(pkt.end(), body.begin(), body.end());

  write_all(sock_fd_, pkt);

  std::uint8_t hdr[21]{};
  read_exact(sock_fd_, hdr);
  const std::int32_t resp_len = get_i32_le(hdr);
  const std::int32_t op_code = get_i32_le(hdr + 12);
  if (op_code != 2013 || resp_len < 26 || resp_len > 32 * 1024 * 1024) {
    throw std::runtime_error("invalid MongoDB OP_MSG response header");
  }
  std::vector<std::uint8_t> resp_body(static_cast<std::size_t>(resp_len - 21));
  read_exact(sock_fd_, resp_body);
  return BsonDocument::decode(resp_body);
}

void MongoClient::authenticate_scram_sha256_locked() {
  std::uint8_t nonce_raw[18];
  if (RAND_bytes(nonce_raw, sizeof(nonce_raw)) != 1) {
    throw std::runtime_error("RAND_bytes failed for SCRAM nonce");
  }
  const std::string cnonce = base64_encode(nonce_raw, sizeof(nonce_raw));
  const std::string bare = "n=" + scram_escape_user(cfg_.username) + ",r=" + cnonce;
  const std::string msg1 = "n,," + bare;

  BsonDocument start_cmd;
  start_cmd.add("saslStart", BsonValue(std::int32_t{1}))
      .add("mechanism", BsonValue(std::string("SCRAM-SHA-256")))
      .add("payload", BsonValue(BsonBinary{0, std::vector<std::uint8_t>(msg1.begin(), msg1.end())}))
      .add("$db", BsonValue(cfg_.auth_source));

  const auto resp1 = send_op_msg_locked(start_cmd);
  if (const auto* ok = resp1.find("ok"); ok == nullptr || ok->as_double() != 1.0) {
    const auto* errmsg = resp1.find("errmsg");
    throw std::runtime_error("MongoDB saslStart failed: " + (errmsg ? errmsg->as_string() : "unknown error"));
  }
  const auto* payload1_bin = resp1.find("payload") ? resp1.find("payload")->as_binary() : nullptr;
  if (!payload1_bin) {
    throw std::runtime_error("MongoDB saslStart missing payload");
  }
  const std::string srv1(payload1_bin->bytes.begin(), payload1_bin->bytes.end());
  const std::string snonce = extract_scram_field(srv1, "r=");
  const std::string salt_b64 = extract_scram_field(srv1, "s=");
  const std::string iter_str = extract_scram_field(srv1, "i=");
  if (snonce.rfind(cnonce, 0) != 0 || salt_b64.empty() || iter_str.empty()) {
    throw std::runtime_error("invalid SCRAM-SHA-256 server-first-message");
  }
  const int iterations = std::stoi(iter_str);
  const auto salt = base64_decode(salt_b64);

  const auto salted_pwd = pbkdf2_sha256(cfg_.password, salt, iterations);
  const std::string ckey_label = "Client Key";
  const std::string skey_label = "Server Key";
  const auto client_key = hmac_sha256(salted_pwd, std::span<const std::uint8_t>(reinterpret_cast<const std::uint8_t*>(ckey_label.data()), ckey_label.size()));
  const auto server_key = hmac_sha256(salted_pwd, std::span<const std::uint8_t>(reinterpret_cast<const std::uint8_t*>(skey_label.data()), skey_label.size()));
  const auto stored_key = sha256_bytes(client_key);

  const std::string final_wo_proof = "c=biws,r=" + snonce;
  const std::string auth_msg = bare + "," + srv1 + "," + final_wo_proof;
  const auto client_sig = hmac_sha256(stored_key, std::span<const std::uint8_t>(reinterpret_cast<const std::uint8_t*>(auth_msg.data()), auth_msg.size()));

  std::vector<std::uint8_t> client_proof(client_key.size());
  for (std::size_t i = 0; i < client_key.size(); ++i) {
    client_proof[i] = static_cast<std::uint8_t>(client_key[i] ^ client_sig[i]);
  }
  const std::string msg2 = final_wo_proof + ",p=" + base64_encode(client_proof.data(), client_proof.size());

  const auto conv_id = resp1.find("conversationId") ? resp1.find("conversationId")->as_int64() : 1;
  BsonDocument cont_cmd;
  cont_cmd.add("saslContinue", BsonValue(std::int32_t{1}))
      .add("conversationId", BsonValue(static_cast<std::int32_t>(conv_id)))
      .add("payload", BsonValue(BsonBinary{0, std::vector<std::uint8_t>(msg2.begin(), msg2.end())}))
      .add("$db", BsonValue(cfg_.auth_source));

  auto resp2 = send_op_msg_locked(cont_cmd);
  if (const auto* ok = resp2.find("ok"); ok == nullptr || ok->as_double() != 1.0) {
    const auto* errmsg = resp2.find("errmsg");
    throw std::runtime_error("MongoDB SCRAM auth failed: " + (errmsg ? errmsg->as_string() : "unknown error"));
  }
  const auto* payload2_bin = resp2.find("payload") ? resp2.find("payload")->as_binary() : nullptr;
  if (payload2_bin) {
    const std::string srv2(payload2_bin->bytes.begin(), payload2_bin->bytes.end());
    const std::string verifier_b64 = extract_scram_field(srv2, "v=");
    const auto expected_srv_sig = hmac_sha256(server_key, std::span<const std::uint8_t>(reinterpret_cast<const std::uint8_t*>(auth_msg.data()), auth_msg.size()));
    if (!verifier_b64.empty() && verifier_b64 != base64_encode(expected_srv_sig.data(), expected_srv_sig.size())) {
      throw std::runtime_error("MongoDB SCRAM server signature verification failed");
    }
  }
  if (resp2.find("done") && !resp2.find("done")->as_bool(true)) {
    BsonDocument fin_cmd;
    fin_cmd.add("saslContinue", BsonValue(std::int32_t{1}))
        .add("conversationId", BsonValue(static_cast<std::int32_t>(conv_id)))
        .add("payload", BsonValue(BsonBinary{0, {}}))
        .add("$db", BsonValue(cfg_.auth_source));
    (void)send_op_msg_locked(fin_cmd);
  }
}

BsonDocument MongoClient::run_command(const BsonDocument& cmd) {
  std::lock_guard<std::mutex> lock(mu_);
  try {
    ensure_connected_locked();
    return send_op_msg_locked(cmd);
  } catch (const std::exception&) {
    disconnect_locked();
    try {
      ensure_connected_locked();
      return send_op_msg_locked(cmd);
    } catch (...) {
      // Never reuse a socket with an unread reply: the next command would receive this one's data.
      disconnect_locked();
      throw;
    }
  }
}

bool MongoClient::ping() {
  try {
    BsonDocument cmd;
    cmd.add("ping", BsonValue(std::int32_t{1})).add("$db", BsonValue(cfg_.database));
    const auto resp = run_command(cmd);
    const auto* ok = resp.find("ok");
    return ok != nullptr && ok->as_double() == 1.0;
  } catch (...) {
    return false;
  }
}

void MongoClient::upsert_doc(const std::string& collection, std::shared_ptr<BsonDocument> filter, std::shared_ptr<BsonDocument> doc) {
  auto updates = std::make_shared<BsonArray>();
  auto upd_entry = std::make_shared<BsonDocument>();
  upd_entry->add("q", BsonValue(std::move(filter)));
  upd_entry->add("u", BsonValue(std::move(doc)));
  upd_entry->add("upsert", BsonValue(true));
  updates->push(BsonValue(std::move(upd_entry)));

  BsonDocument cmd;
  cmd.add("update", BsonValue(collection));
  cmd.add("updates", BsonValue(std::move(updates)));
  cmd.add("$db", BsonValue(cfg_.database));

  const auto resp = run_command(cmd);
  if (const auto* ok = resp.find("ok"); ok == nullptr || ok->as_double() != 1.0) {
    const auto* errmsg = resp.find("errmsg");
    throw std::runtime_error("MongoDB update " + collection + " failed: " + (errmsg ? errmsg->as_string() : "unknown"));
  }
  if (const auto* write_errs = resp.find("writeErrors") ? resp.find("writeErrors")->as_array() : nullptr;
      write_errs != nullptr && !write_errs->items.empty()) {
    const auto* first_err = write_errs->items.front().as_doc();
    const auto* errmsg = first_err ? first_err->find("errmsg") : nullptr;
    throw std::runtime_error("MongoDB schema/write error in " + collection + ": " + (errmsg ? errmsg->as_string() : "writeError"));
  }
}

std::vector<Json::Value> MongoClient::find_docs(
    const std::string& collection,
    std::shared_ptr<BsonDocument> filter,
    std::shared_ptr<BsonDocument> sort,
    std::int32_t limit) {
  BsonDocument cmd;
  cmd.add("find", BsonValue(collection));
  cmd.add("filter", BsonValue(std::move(filter)));
  const std::int32_t effective_limit = limit > 0 ? limit : std::int32_t{50};
  cmd.add("limit", BsonValue(effective_limit));
  // Only firstBatch is read, and its default size is 101 documents.
  cmd.add("batchSize", BsonValue(effective_limit));
  cmd.add("singleBatch", BsonValue(true));
  if (sort) {
    cmd.add("sort", BsonValue(std::move(sort)));
  }
  cmd.add("$db", BsonValue(cfg_.database));

  const auto resp = run_command(cmd);
  if (const auto* ok = resp.find("ok"); ok == nullptr || ok->as_double() != 1.0) {
    const auto* errmsg = resp.find("errmsg");
    throw std::runtime_error("MongoDB find " + collection + " failed: " + (errmsg ? errmsg->as_string() : "unknown"));
  }
  std::vector<Json::Value> out;
  const auto* cursor = resp.find("cursor") ? resp.find("cursor")->as_doc() : nullptr;
  const auto* batch = (cursor && cursor->find("firstBatch")) ? cursor->find("firstBatch")->as_array() : nullptr;
  if (!batch) {
    return out;
  }
  out.reserve(batch->items.size());
  for (const auto& item : batch->items) {
    if (const auto* d = item.as_doc()) {
      out.push_back(d->to_json());
    }
  }
  return out;
}

void MongoClient::save_strategy(const StrategyDefinitionDoc& d) {
  auto filter = std::make_shared<BsonDocument>();
  filter->add("strategy_id", BsonValue(d.strategy_id));
  if (!d.owner_id.empty()) {
    filter->add("owner_id", BsonValue(d.owner_id));
  }

  auto params = std::make_shared<BsonDocument>();
  params->add("strategy_type", BsonValue(d.strategy_type))
      .add("fast_period", BsonValue(static_cast<std::int64_t>(d.config.fast_period)))
      .add("slow_period", BsonValue(static_cast<std::int64_t>(d.config.slow_period)))
      .add("use_ema", BsonValue(d.config.use_ema))
      .add("rsi_period", BsonValue(static_cast<std::int64_t>(d.config.rsi_period)))
      .add("rsi_oversold", BsonValue(d.config.rsi_oversold))
      .add("rsi_overbought", BsonValue(d.config.rsi_overbought))
      .add("initial_capital", BsonValue(d.config.initial_capital))
      .add("position_size_pct", BsonValue(d.config.position_size_pct))
      .add("fee_bps", BsonValue(d.config.fee_bps))
      .add("slippage_bps", BsonValue(d.config.slippage_bps))
      .add("stop_loss_pct", BsonValue(d.config.stop_loss_pct))
      .add("take_profit_pct", BsonValue(d.config.take_profit_pct));

  auto doc = std::make_shared<BsonDocument>();
  doc->add("strategy_id", BsonValue(d.strategy_id));
  doc->add("owner_id", BsonValue(d.owner_id));
  doc->add("name", BsonValue(d.name));
  doc->add("strategy_type", BsonValue(d.strategy_type));
  doc->add("description", BsonValue(d.description));
  doc->add("parameters", BsonValue(std::move(params)));
  doc->add("schema_version", BsonValue(d.schema_version));
  doc->add("created_at", BsonValue(d.created_at));
  doc->add("updated_at", BsonValue(d.updated_at));

  upsert_doc("strategy_definitions", std::move(filter), std::move(doc));
}

std::vector<Json::Value> MongoClient::list_strategies(const std::string& owner_id, std::int32_t limit) {
  auto filter = std::make_shared<BsonDocument>();
  if (!owner_id.empty()) {
    filter->add("owner_id", BsonValue(owner_id));
  }
  auto sort = std::make_shared<BsonDocument>();
  sort->add("name", BsonValue(std::int32_t{1}));
  return find_docs("strategy_definitions", std::move(filter), std::move(sort), limit);
}

void MongoClient::save_backtest_run(const tickr::backtesting::BacktestResult& res, const std::string& status) {
  auto filter = std::make_shared<BsonDocument>();
  filter->add("run_id", BsonValue(res.run_id));
  if (!res.owner_id.empty()) {
    filter->add("owner_id", BsonValue(res.owner_id));
  }

  auto metrics = std::make_shared<BsonDocument>();
  metrics->add("total_return_pct", BsonValue(res.metrics.total_return_pct))
      .add("annualized_return_pct", BsonValue(res.metrics.annualized_return_pct))
      .add("annualized_volatility_pct", BsonValue(res.metrics.annualized_volatility_pct))
      .add("sharpe_ratio", BsonValue(res.metrics.sharpe_ratio))
      .add("sortino_ratio", BsonValue(res.metrics.sortino_ratio))
      .add("max_drawdown_pct", BsonValue(res.metrics.max_drawdown_pct))
      .add("value_at_risk_95_pct", BsonValue(res.metrics.value_at_risk_95_pct))
      .add("win_rate_pct", BsonValue(res.win_rate_pct))
      .add("profit_factor", BsonValue(res.profit_factor))
      .add("total_trades", BsonValue(static_cast<std::int64_t>(res.trades.size())))
      .add("winning_trades", BsonValue(static_cast<std::int64_t>(res.winning_trades)))
      .add("losing_trades", BsonValue(static_cast<std::int64_t>(res.losing_trades)))
      .add("final_equity", BsonValue(res.final_equity));

  auto trades_arr = std::make_shared<BsonArray>();
  for (const auto& tr : res.trades) {
    auto td = std::make_shared<BsonDocument>();
    td->add("entry_time", BsonValue(tr.entry_time))
        .add("exit_time", BsonValue(tr.exit_time))
        .add("side", BsonValue(tr.side))
        .add("quantity", BsonValue(tr.quantity))
        .add("entry_price", BsonValue(tr.entry_price))
        .add("exit_price", BsonValue(tr.exit_price))
        .add("fees_paid", BsonValue(tr.fees_paid))
        .add("pnl", BsonValue(tr.pnl))
        .add("return_pct", BsonValue(tr.return_pct))
        .add("exit_reason", BsonValue(tr.exit_reason));
    trades_arr->push(BsonValue(std::move(td)));
  }

  // Cap stored curve points cleanly to keep individual MongoDB documents compact (< 16MB rule).
  auto eq_arr = std::make_shared<BsonArray>();
  const std::size_t step = res.equity_curve.size() > 500 ? (res.equity_curve.size() / 500) : 1;
  for (std::size_t i = 0; i < res.equity_curve.size(); ++i) {
    // Always keep the last bar so the stored curve ends at final_equity.
    if (i % step != 0 && i + 1 != res.equity_curve.size()) {
      continue;
    }
    const auto& pt = res.equity_curve[i];
    auto pd = std::make_shared<BsonDocument>();
    pd->add("timestamp", BsonValue(pt.timestamp))
        .add("equity", BsonValue(pt.equity))
        .add("drawdown_pct", BsonValue(pt.drawdown_pct));
    eq_arr->push(BsonValue(std::move(pd)));
  }

  const auto now = BsonUtcDate::now();
  auto doc = std::make_shared<BsonDocument>();
  doc->add("run_id", BsonValue(res.run_id));
  doc->add("strategy_id", BsonValue(res.strategy_id));
  doc->add("owner_id", BsonValue(res.owner_id));
  doc->add("exchange_id", BsonValue(res.exchange_id));
  doc->add("symbol", BsonValue(res.symbol));
  doc->add("strategy_type", BsonValue(res.config.strategy_type));
  doc->add("initial_capital", BsonValue(res.config.initial_capital));
  doc->add("status", BsonValue(status));
  doc->add("metrics", BsonValue(std::move(metrics)));
  doc->add("trades", BsonValue(std::move(trades_arr)));
  doc->add("equity_curve", BsonValue(std::move(eq_arr)));
  doc->add("schema_version", BsonValue(std::int32_t{1}));
  doc->add("created_at", BsonValue(now));
  doc->add("updated_at", BsonValue(now));

  upsert_doc("backtest_runs", std::move(filter), std::move(doc));
}

std::optional<Json::Value> MongoClient::get_backtest_run(const std::string& owner_id, const std::string& run_id) {
  auto filter = std::make_shared<BsonDocument>();
  filter->add("run_id", BsonValue(run_id));
  if (!owner_id.empty()) {
    filter->add("owner_id", BsonValue(owner_id));
  }
  const auto docs = find_docs("backtest_runs", std::move(filter), nullptr, 1);
  if (docs.empty()) {
    return std::nullopt;
  }
  return docs.front();
}

std::vector<Json::Value> MongoClient::list_backtest_runs(const std::string& owner_id, std::int32_t limit) {
  auto filter = std::make_shared<BsonDocument>();
  if (!owner_id.empty()) {
    filter->add("owner_id", BsonValue(owner_id));
  }
  auto sort = std::make_shared<BsonDocument>();
  sort->add("created_at", BsonValue(std::int32_t{-1}));
  return find_docs("backtest_runs", std::move(filter), std::move(sort), limit);
}

void MongoClient::save_strategy_comparison(const tickr::backtesting::StrategyComparison& cmp) {
  auto filter = std::make_shared<BsonDocument>();
  filter->add("comparison_id", BsonValue(cmp.comparison_id));
  if (!cmp.owner_id.empty()) {
    filter->add("owner_id", BsonValue(cmp.owner_id));
  }

  auto run_ids_arr = std::make_shared<BsonArray>();
  for (const auto& rid : cmp.run_ids) {
    run_ids_arr->push(BsonValue(rid));
  }

  auto ranked_arr = std::make_shared<BsonArray>();
  for (const auto& entry : cmp.ranked_entries) {
    auto ed = std::make_shared<BsonDocument>();
    ed->add("run_id", BsonValue(entry.run_id))
        .add("strategy_id", BsonValue(entry.strategy_id))
        .add("symbol", BsonValue(entry.symbol))
        .add("total_return_pct", BsonValue(entry.total_return_pct))
        .add("sharpe_ratio", BsonValue(entry.sharpe_ratio))
        .add("max_drawdown_pct", BsonValue(entry.max_drawdown_pct))
        .add("win_rate_pct", BsonValue(entry.win_rate_pct))
        .add("rank_by_sharpe", BsonValue(static_cast<std::int64_t>(entry.rank_by_sharpe)));
    ranked_arr->push(BsonValue(std::move(ed)));
  }

  auto doc = std::make_shared<BsonDocument>();
  doc->add("comparison_id", BsonValue(cmp.comparison_id));
  doc->add("owner_id", BsonValue(cmp.owner_id));
  doc->add("run_ids", BsonValue(std::move(run_ids_arr)));
  doc->add("best_run_id", BsonValue(cmp.best_run_id));
  doc->add("ranked_entries", BsonValue(std::move(ranked_arr)));
  doc->add("schema_version", BsonValue(std::int32_t{1}));
  doc->add("created_at", BsonValue(BsonUtcDate::now()));

  upsert_doc("strategy_comparisons", std::move(filter), std::move(doc));
}

std::vector<Json::Value> MongoClient::list_comparisons(const std::string& owner_id, std::int32_t limit) {
  auto filter = std::make_shared<BsonDocument>();
  if (!owner_id.empty()) {
    filter->add("owner_id", BsonValue(owner_id));
  }
  auto sort = std::make_shared<BsonDocument>();
  sort->add("created_at", BsonValue(std::int32_t{-1}));
  return find_docs("strategy_comparisons", std::move(filter), std::move(sort), limit);
}

void MongoClient::save_report(const AnalyticsReportDoc& doc_in) {
  auto filter = std::make_shared<BsonDocument>();
  filter->add("report_id", BsonValue(doc_in.report_id));
  if (!doc_in.owner_id.empty()) {
    filter->add("owner_id", BsonValue(doc_in.owner_id));
  }

  auto doc = std::make_shared<BsonDocument>();
  doc->add("report_id", BsonValue(doc_in.report_id))
      .add("owner_id", BsonValue(doc_in.owner_id))
      .add("report_type", BsonValue(doc_in.report_type))
      .add("summary", BsonValue(json_to_bson_doc(doc_in.summary)))
      .add("schema_version", BsonValue(doc_in.schema_version))
      .add("created_at", BsonValue(doc_in.created_at));

  upsert_doc("analytics_reports", std::move(filter), std::move(doc));
}

std::vector<Json::Value> MongoClient::list_reports(const std::string& owner_id, std::int32_t limit) {
  auto filter = std::make_shared<BsonDocument>();
  if (!owner_id.empty()) {
    filter->add("owner_id", BsonValue(owner_id));
  }
  auto sort = std::make_shared<BsonDocument>();
  sort->add("created_at", BsonValue(std::int32_t{-1}));
  return find_docs("analytics_reports", std::move(filter), std::move(sort), limit);
}

void MongoClient::save_scenario(const SimulationScenarioDoc& doc_in) {
  auto filter = std::make_shared<BsonDocument>();
  filter->add("scenario_id", BsonValue(doc_in.scenario_id));
  if (!doc_in.owner_id.empty()) {
    filter->add("owner_id", BsonValue(doc_in.owner_id));
  }

  auto doc = std::make_shared<BsonDocument>();
  doc->add("scenario_id", BsonValue(doc_in.scenario_id));
  doc->add("owner_id", BsonValue(doc_in.owner_id));
  doc->add("name", BsonValue(doc_in.name));
  doc->add("regime", BsonValue(doc_in.regime));
  doc->add("symbol", BsonValue(doc_in.symbol));
  doc->add("drift_annualized_pct", BsonValue(doc_in.drift_annualized_pct));
  doc->add("volatility_annualized_pct", BsonValue(doc_in.volatility_annualized_pct));
  doc->add("shock_pct", BsonValue(doc_in.shock_pct));
  doc->add("description", BsonValue(doc_in.description));
  doc->add("schema_version", BsonValue(doc_in.schema_version));
  doc->add("created_at", BsonValue(doc_in.created_at));

  upsert_doc("simulation_scenarios", std::move(filter), std::move(doc));
}

std::vector<Json::Value> MongoClient::list_scenarios(const std::string& owner_id, std::int32_t limit) {
  auto filter = std::make_shared<BsonDocument>();
  if (!owner_id.empty()) {
    filter->add("owner_id", BsonValue(owner_id));
  }
  auto sort = std::make_shared<BsonDocument>();
  sort->add("created_at", BsonValue(std::int32_t{-1}));
  return find_docs("simulation_scenarios", std::move(filter), std::move(sort), limit);
}

} // namespace tickr::persistence

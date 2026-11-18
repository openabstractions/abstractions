// The C++ ChatStore's upload loop and chat call: a store that keeps answering
// the same offset ends the upload, a stored list reads back a slice at a time
// as its whole encoding, a request takes its chat@3 spelling, and a cancelled chat call returns.
#include <abstraction/inference/chat_store.hpp>
#include <atomic>
#include <chrono>
#include <condition_variable>
#include <cstdio>
#include <cstring>
#include <fstream>
#include <future>
#include <iterator>
#include <map>
#include <mutex>
#include <optional>
#include <regex>
#include <string>
#include <thread>
#include <vector>
#ifdef _WIN32
#include <windows.h>
#else
#include <sys/socket.h>
#include <sys/un.h>
#include <unistd.h>
#endif

namespace {
namespace inf = abstraction::inference;
namespace cs = abstraction::inference::chat_store_detail;
namespace api = abstraction::inference::api;
namespace storage = abstraction::storage;
namespace ipc = abstraction::ipc;
using namespace std::chrono_literals;

int failures = 0;
void check(bool ok, const char* what) { if (!ok) { std::fprintf(stderr, "FAIL: %s\n", what); ++failures; } }

// A peer that accepts one connection and never answers.
class QuietPeer {
public:
 std::string path;
 QuietPeer() {
  const auto suffix = std::to_string(std::chrono::steady_clock::now().time_since_epoch().count());
#ifdef _WIN32
  path = "\\\\.\\pipe\\oa-chat-store-" + suffix;
  std::wstring wide(path.begin(), path.end());
  listener_ = CreateNamedPipeW(wide.c_str(), PIPE_ACCESS_DUPLEX, PIPE_TYPE_BYTE | PIPE_WAIT, 1, 1024, 1024, 0, nullptr);
#else
  path = "/tmp/oa-chat-store-" + suffix;
  listener_ = socket(AF_UNIX, SOCK_STREAM, 0);
  sockaddr_un addr{}; addr.sun_family = AF_UNIX; std::memcpy(addr.sun_path, path.c_str(), path.size());
  bind(listener_, reinterpret_cast<sockaddr*>(&addr), sizeof(addr)); listen(listener_, 1);
#endif
  worker_ = std::thread([this] {
#ifdef _WIN32
   ConnectNamedPipe(listener_, nullptr);
#else
   const int peer = accept(listener_, nullptr, nullptr);
#endif
   std::unique_lock<std::mutex> lock(mu_); cv_.wait(lock, [this] { return release_; });
#ifdef _WIN32
   DisconnectNamedPipe(listener_);
#else
   if (peer >= 0) close(peer);
#endif
  });
 }
 ~QuietPeer() {
  { std::lock_guard<std::mutex> lock(mu_); release_ = true; }
  cv_.notify_all();
#ifdef _WIN32
  CancelSynchronousIo(worker_.native_handle()); worker_.join(); CloseHandle(listener_);
#else
  shutdown(listener_, SHUT_RDWR); worker_.join(); close(listener_); unlink(path.c_str());
#endif
 }
private:
#ifdef _WIN32
 HANDLE listener_;
#else
 int listener_;
#endif
 std::thread worker_; std::mutex mu_; std::condition_variable cv_; bool release_ = false;
};

// A content store on its own endpoint that fails one call as a row of
// store-failures.json says and answers every other call well. Each
// connection carries one exchange: the store refuses the channel opening
// word and answers a session request with single-exchange.
//   answer   the call answers with that outcome word
//   thrown   the call fails with that service error code
//   stalled  an append answers accepted at the offset it was sent
//   status 2 the store reads the call and closes without a reply
//   status 3 the store sends half of its reply and closes; the caller's
//            read ends short
//   status 10 the store stops listening before the call connects
class FakeStore : public storage::content::ContentReader, public storage::content::ContentWriter {
public:
 std::string path;
 FakeStore(std::string call, std::string how, std::string answer)
     : call_(std::move(call)), how_(std::move(how)), answer_(std::move(answer)) {
  static std::atomic<int> seq{0};
  const auto suffix = std::to_string(std::chrono::steady_clock::now().time_since_epoch().count()) + "-" + std::to_string(++seq);
#ifdef _WIN32
  path = "\\\\.\\pipe\\oa-fake-store-" + suffix;
#else
  path = "/tmp/oa-fake-store-" + suffix;
  listener_ = socket(AF_UNIX, SOCK_STREAM, 0);
  sockaddr_un addr{}; addr.sun_family = AF_UNIX; std::memcpy(addr.sun_path, path.c_str(), path.size());
  bind(listener_, reinterpret_cast<sockaddr*>(&addr), sizeof(addr)); listen(listener_, 16);
#endif
  acceptor_ = std::thread([this] { accept_loop(); });
 }
 ~FakeStore() {
  stop_listening();
  std::vector<std::thread> workers;
  { std::lock_guard<std::mutex> lock(mu_); workers.swap(workers_); }
  for (auto& w : workers) w.join();
 }

 storage::content::OpenResult open(const std::string&) override { return {}; }
 storage::content::ReadResult read(const std::string&, const std::int64_t&, const std::int64_t&) override { return {}; }
 storage::content::CloseResult close(const std::string&) override { return {}; }
 storage::content::MissingResult missing(const std::vector<std::string>& digests) override {
  storage::content::MissingResult r;
  if (failing("missing")) { r.outcome = *storage::content::parse_missing_outcome(answer_); return r; }
  r.outcome = storage::content::MissingOutcome::Answered;
  r.missing = digests;
  return r;
 }
 storage::content::BeginResult begin(const std::string&, const std::string& digest, const std::int64_t& size) override {
  storage::content::BeginResult r;
  if (failing("begin")) { r.outcome = *storage::content::parse_begin_outcome(answer_); return r; }
  if (call_ == "append" && how_ == "status" && answer_ == "10") stop_listening();
  std::lock_guard<std::mutex> lock(mu_);
  const std::string handle = "h" + std::to_string(++begun_);
  uploads_[handle] = storage::content::Upload{handle, digest, size, 0};
  r.outcome = storage::content::BeginOutcome::Started;
  r.upload = uploads_[handle];
  r.limit = std::int64_t(1) << 40;
  return r;
 }
 storage::content::AppendResult append(const std::string& handle, const std::int64_t& offset, const std::vector<std::uint8_t>& data) override {
  storage::content::AppendResult r;
  if (failing("append")) {
   if (how_ == "stalled") { r.outcome = storage::content::AppendOutcome::Accepted; r.received = offset; return r; }
   r.outcome = *storage::content::parse_append_outcome(answer_);
   return r;
  }
  const auto end = offset + static_cast<std::int64_t>(data.size());
  bool last = false;
  {
   std::lock_guard<std::mutex> lock(mu_);
   auto& u = uploads_[handle];
   u.received = end;
   last = end == u.size;
  }
  if (last && call_ == "commit" && how_ == "status" && answer_ == "10") stop_listening();
  r.outcome = storage::content::AppendOutcome::Accepted;
  r.received = end;
  return r;
 }
 storage::content::CommitResult commit(const std::string& handle) override {
  storage::content::CommitResult r;
  if (failing("commit")) { r.outcome = *storage::content::parse_commit_outcome(answer_); return r; }
  std::lock_guard<std::mutex> lock(mu_);
  const auto u = uploads_[handle];
  uploads_.erase(handle);
  r.outcome = storage::content::CommitOutcome::Committed;
  r.stored = storage::content::Stored{u.digest, u.size, storage::content::Evidence::Hashed};
  return r;
 }
 storage::content::AbortResult abort(const std::string& handle) override {
  std::lock_guard<std::mutex> lock(mu_);
  uploads_.erase(handle);
  storage::content::AbortResult r; r.outcome = storage::content::AbortOutcome::Aborted;
  return r;
 }
 storage::content::WriterUsageResult usage() override {
  storage::content::WriterUsageResult r; r.outcome = storage::content::WriterUsageOutcome::Unavailable;
  return r;
 }

private:
#ifdef _WIN32
 using Conn = HANDLE;
 static bool read_exact(Conn c, void* buf, std::size_t n) {
  auto* p = static_cast<char*>(buf);
  while (n) { DWORD got = 0; if (!ReadFile(c, p, static_cast<DWORD>(n), &got, nullptr) || got == 0) return false; p += got; n -= got; }
  return true;
 }
 static bool write_all(Conn c, const void* buf, std::size_t n) {
  auto* p = static_cast<const char*>(buf);
  while (n) { DWORD put = 0; if (!WriteFile(c, p, static_cast<DWORD>(n), &put, nullptr)) return false; p += put; n -= put; }
  return true;
 }
 static void finish(Conn c, bool drain) {
  if (drain) { FlushFileBuffers(c); char b; DWORD got; while (ReadFile(c, &b, 1, &got, nullptr) && got) {} }
  DisconnectNamedPipe(c); CloseHandle(c);
 }
#else
 using Conn = int;
 static bool read_exact(Conn c, void* buf, std::size_t n) {
  auto* p = static_cast<char*>(buf);
  while (n) { const auto got = ::read(c, p, n); if (got <= 0) return false; p += got; n -= static_cast<std::size_t>(got); }
  return true;
 }
 static bool write_all(Conn c, const void* buf, std::size_t n) {
  auto* p = static_cast<const char*>(buf);
  while (n) { const auto put = ::write(c, p, n); if (put <= 0) return false; p += put; n -= static_cast<std::size_t>(put); }
  return true;
 }
 static void finish(Conn c, bool drain) {
  if (drain) { shutdown(c, SHUT_WR); char b; while (::read(c, &b, 1) > 0) {} }
  ::close(c);
 }
#endif
 static std::uint32_t get_u32(const unsigned char* b) { return std::uint32_t(b[0]) << 24 | std::uint32_t(b[1]) << 16 | std::uint32_t(b[2]) << 8 | b[3]; }
 static void put_u32(unsigned char* b, std::uint32_t v) { b[0] = v >> 24; b[1] = v >> 16; b[2] = v >> 8; b[3] = static_cast<unsigned char>(v); }

 // failing reports whether call is the row's call and marks how this
 // connection ends when the row fails it at the transport.
 bool failing(const char* call) {
  if (call_ != call) return false;
  if (how_ == "thrown") throw storage::content::ServiceError(answer_, "");
  if (how_ == "status") ending_ = answer_ == "3" ? Ending::Half : Ending::Dropped;
  return how_ != "status";
 }

 void accept_loop() {
  for (;;) {
#ifdef _WIN32
   std::wstring wide(path.begin(), path.end());
   HANDLE c = CreateNamedPipeW(wide.c_str(), PIPE_ACCESS_DUPLEX, PIPE_TYPE_BYTE | PIPE_WAIT, PIPE_UNLIMITED_INSTANCES, 65536, 65536, 0, nullptr);
   if (c == INVALID_HANDLE_VALUE) break;
   const bool ok = ConnectNamedPipe(c, nullptr) || GetLastError() == ERROR_PIPE_CONNECTED;
   if (stop_ || !ok) { CloseHandle(c); break; }
#else
   const int c = accept(listener_, nullptr, nullptr);
   if (c < 0) break;
   if (stop_) { ::close(c); break; }
#endif
   std::lock_guard<std::mutex> lock(mu_);
   workers_.emplace_back([this, c] { serve(c); });
  }
  accepting_ = false;
 }

 // stop_listening closes the endpoint: a later connect finds no store.
 void stop_listening() {
  if (stop_.exchange(true)) return;
#ifdef _WIN32
  std::wstring wide(path.begin(), path.end());
  while (accepting_) {
   HANDLE wake = CreateFileW(wide.c_str(), GENERIC_READ | GENERIC_WRITE, 0, nullptr, OPEN_EXISTING, 0, nullptr);
   if (wake != INVALID_HANDLE_VALUE) CloseHandle(wake);
   std::this_thread::yield();
  }
#else
  shutdown(listener_, SHUT_RDWR); ::close(listener_); unlink(path.c_str());
#endif
  acceptor_.join();
 }

 void serve(Conn c) {
  unsigned char header[4];
  if (!read_exact(c, header, 4)) return finish(c, false);
  auto word = get_u32(header);
  // A channel opening word is refused as oversized: the caller then uses
  // single exchanges.
  if (word == 0xBFFFFFFEu) return finish(c, false);
  if (word & 0x80000000u) {
   unsigned char single[4]; put_u32(single, 0x40000000u);
   if (!write_all(c, single, 4)) return finish(c, false);
  }
  std::string frame(word & 0x3FFFFFFFu, '\0');
  if (!frame.empty() && !read_exact(c, frame.data(), frame.size())) return finish(c, false);
  ending_ = Ending::Reply;
  std::string reply;
  try {
   if (storage::content::service_name(frame) == "abstraction.storage/content-reader@1") {
    storage::content::ContentReaderDispatcher d(static_cast<storage::content::ContentReader&>(*this));
    reply = d.exchange_frame(frame);
   } else {
    storage::content::ContentWriterDispatcher d(static_cast<storage::content::ContentWriter&>(*this));
    reply = d.exchange_frame(frame);
   }
  } catch (const std::exception& e) {
   std::fprintf(stderr, "fake store: %s\n", e.what());
   return finish(c, false);
  }
  if (ending_ == Ending::Dropped) return finish(c, false);
  unsigned char out[4]; put_u32(out, static_cast<std::uint32_t>(reply.size()));
  if (!write_all(c, out, 4)) return finish(c, false);
  const auto n = ending_ == Ending::Half ? reply.size() / 2 : reply.size();
  write_all(c, reply.data(), n);
  finish(c, ending_ == Ending::Reply);
 }

 enum class Ending { Reply, Dropped, Half };
 static thread_local Ending ending_;
 std::string call_, how_, answer_;
#ifndef _WIN32
 int listener_ = -1;
#endif
 std::thread acceptor_;
 std::atomic<bool> stop_{false}, accepting_{true};
 std::mutex mu_;
 std::vector<std::thread> workers_;
 std::map<std::string, storage::content::Upload> uploads_;
 int begun_ = 0;
};
thread_local FakeStore::Ending FakeStore::ending_ = FakeStore::Ending::Reply;

void stuck_offset_ends() {
 storage::content::Upload u{"handle", std::string(64, 'a'), 200000, 0};
 int appends = 0;
 auto stuck = [&](const storage::content::Upload&, std::int64_t offset, const std::vector<std::uint8_t>&) {
  ++appends;
  return storage::content::AppendResult{storage::content::AppendOutcome::OutOfOrder, offset};
 };
 auto zeros = [](std::int64_t, std::int64_t n, std::vector<std::uint8_t>& part) { part.assign(static_cast<std::size_t>(n), 0); };
 try {
  storage::writer_detail::append_all(u, u.size, stuck, zeros);
  check(false, "a store answering the same offset ended the upload");
 } catch (const storage::WriteOutcome& e) {
  check(e.outcome == "unavailable" && appends == 1, "a stuck offset ends unavailable after one append");
 }
}

api::ChatMessage text(const std::string& s) {
 api::ChatMessage m; m.role = api::Role::User;
 api::ChatInputPart p; p.kind = api::PartKind::Text; p.text = s;
 m.parts.push_back(p);
 return m;
}

void list_reads_in_slices() {
 std::vector<cs::Item> items;
 for (int i = 0; i < 5; ++i) {
  auto m = text(std::string(40000 + i * 7, char('a' + i)));
  const auto size = cs::message_encoding(m).size();
  items.push_back(cs::Item{m, size});
 }
 const auto whole = cs::list_bytes(items);
 auto piece = cs::list_piece(items);
 std::string read;
 std::vector<std::uint8_t> part;
 for (std::int64_t o = 0; o < static_cast<std::int64_t>(piece.size); o += 65536) {
  piece.read(o, std::min<std::int64_t>(65536, static_cast<std::int64_t>(piece.size) - o), part);
  read.append(part.begin(), part.end());
 }
 check(piece.size == whole.size() && read == whole && piece.digest == cs::digest_of(whole), "a stored list reads back in slices as its encoding");
}

void chat3_spelling() {
 api::RequestV4 r;
 r.content.messages.push_back(text("hello"));
 api::ChatOptionsV4 o; o.max_output = 7; o.reasoning = api::ChatReasoningV4{"max", 99};
 r.content.options = o;
 const auto older = cs::down(r);
 check(older && older->content.messages.size() == 1 && older->content.options && older->content.options->max_output == 7 &&
       older->content.options->reasoning && older->content.options->reasoning->effort == api::ChatReasoningEffort::High &&
       older->content.options->reasoning->budget == 99, "chat@3 spells max as high and keeps the request");
 r.content.message_lists.push_back(std::string("sha256:") + std::string(64, '0'));
 check(!cs::down(r), "a request with stored lists has no chat@3 spelling");
 r.content.message_lists.clear();
 r.content.tool_lists.push_back(std::string("sha256:") + std::string(64, '0'));
 check(!cs::down(r), "a request with stored tool lists has no chat@3 spelling");
}

// A newest message of a 2 MiB tool result travels: the result goes by
// digest. With the options exactly one frame less the newest message, the
// cut keeps every message.
void cut_edges() {
 api::RequestV4 r;
 r.content.messages.push_back(text("hello"));
 api::ChatMessage result;
 result.role = api::Role::Tool;
 api::ChatInputPart p;
 p.kind = api::PartKind::ToolResult;
 p.call_id = "call-1";
 p.text = std::string(2u << 20, 'r');
 result.parts.push_back(p);
 r.content.messages.push_back(result);
 std::map<std::string, cs::Piece> pieces;
 try {
  const auto sent = inf::ChatStore::cut(r, 1u << 20, pieces);
  check(!sent.content.messages.empty() && !sent.content.messages.back().parts[0].digest.empty() &&
            pieces.count(sent.content.messages.back().parts[0].digest) == 1,
        "a newest message of a 2 MiB tool result travels with the result by digest");
 } catch (const std::exception& e) {
  std::fprintf(stderr, "%s\n", e.what());
  check(false, "a newest message of a 2 MiB tool result travels");
 }
 {
  api::RequestV4 big;
  big.content.messages.push_back(text("hello"));
  api::ChatTool t;
  t.name = "huge";
  t.description = std::string((64u << 20) + 1, 'd');
  t.parameters = "{}";
  big.content.tools.push_back(std::move(t));
  pieces.clear();
  try {
   inf::ChatStore::cut(big, 1u << 20, pieces);
   check(false, "a tool past 64 MiB cannot travel");
  } catch (const inf::RequestCannotTravel&) {
  } catch (const std::exception& e) {
   std::fprintf(stderr, "%s\n", e.what());
   check(false, "a tool past 64 MiB reads as cannot travel, not as the encoder's refusal");
  }
 }
 for (std::size_t frame = 200; frame < 400; ++frame) {
  api::RequestV4 q;
  for (int i = 0; i < 6; ++i) q.content.messages.push_back(text("message " + std::to_string(i) + std::string(40, 'x')));
  pieces.clear();
  try {
   const auto sent = inf::ChatStore::cut(q, frame, pieces);
   check(cs::request_size(sent) <= frame, "a cut request fits its frame");
  } catch (const inf::RequestCannotTravel& e) {
   check(std::string(e.what()).find("lost") == std::string::npos, "a cut keeps every message");
  }
 }
}

void cancelled_call_returns() {
 QuietPeer peer;
 ipc::CancellationSource source;
 const inf::ChatStore store = inf::ChatStore(peer.path, storage::Client(peer.path), storage::Writer(peer.path)).with_cancellation(source.token());
 api::RequestV4 r;
 r.content.messages.push_back(text("hello"));
 auto call = std::async(std::launch::async, [&] {
  try { store.start(r); return false; } catch (const std::exception&) { return true; }
 });
 check(call.wait_for(200ms) == std::future_status::timeout, "the chat call waited on a quiet runtime");
 source.cancel();
 const bool ready = call.wait_for(2s) == std::future_status::ready;
 check(ready, "a cancelled chat call returns");
 if (ready) check(call.get(), "a cancelled chat call reports an error");
}
// store_failures runs each row of store-failures.json through
// ChatStore::prepare against a FakeStore and checks the kind the caller
// reads: unavailable, refused, cannot_travel, full or forbidden. A row
// whose answer the call's outcomes cannot carry, and a status 8 on an
// append or commit, which only a store failing its proof before every call
// causes, are left out with a line saying why.
int store_failures(const char* table) {
 std::ifstream in(table, std::ios::binary);
 if (!in) { std::fprintf(stderr, "cannot read %s\n", table); return 2; }
 const std::string data((std::istreambuf_iterator<char>(in)), std::istreambuf_iterator<char>());
 const std::regex object("\\{[^{}]*\\}"), field("\"(\\w+)\"\\s*:\\s*\"([^\"]*)\"");
 api::RequestV4 r;
 for (int i = 0; i < 1000; ++i) r.content.messages.push_back(text(std::to_string(i) + std::string(2048, 'x')));
 int rows = 0, ran = 0;
 for (std::sregex_iterator o(data.begin() + static_cast<std::ptrdiff_t>(data.find("\"rows\"")), data.end(), object), end; o != end; ++o) {
  std::map<std::string, std::string> row;
  const std::string body = o->str();
  for (std::sregex_iterator f(body.begin(), body.end(), field); f != std::sregex_iterator(); ++f) row[(*f)[1]] = (*f)[2];
  ++rows;
  const auto &call = row["call"], &how = row["how"], &answer = row["answer"];
  const std::string name = call + " " + how + " " + answer;
  bool carried = true;
  if (how == "answer") {
   if (call == "missing") carried = storage::content::parse_missing_outcome(answer).has_value();
   if (call == "begin") carried = storage::content::parse_begin_outcome(answer).has_value();
   if (call == "append") carried = storage::content::parse_append_outcome(answer).has_value();
   if (call == "commit") carried = storage::content::parse_commit_outcome(answer).has_value();
  }
  if (!carried) { std::printf("left out: %s: the store contract has no such outcome for this call\n", name.c_str()); continue; }
  if (how == "status" && answer == "8" && call != "missing" && call != "begin") {
   std::printf("left out: %s: a store that fails its proof fails the first call to its endpoint\n", name.c_str());
   continue;
  }
  ++ran;
  FakeStore fake(call, how, answer);
  const std::string absent = fake.path + "-absent";
  std::string reader = fake.path, writer = fake.path;
  if (how == "status" && answer == "10" && call == "missing") reader = absent;
  if (how == "status" && answer == "10" && call == "begin") writer = absent;
  std::optional<ipc::ServerExpectation> proof;
  // A server expectation the fake store cannot meet: the caller reads the
  // store as untrusted.
  if (how == "status" && answer == "8") proof = ipc::ServerExpectation{1, "S-1-5-18", "C:\\absent\\oa-not-the-runtime.exe"};
  storage::Client client(reader);
  storage::Writer write(writer);
  if (call == "missing") client = client.with_server_expectation(proof);
  if (call == "begin") write = write.with_server_expectation(proof);
  const inf::ChatStore store(fake.path, client, write);
  std::string got, detail;
  try {
   store.prepare(r, false);
   got = "accepted";
  } catch (const inf::StoreUnavailable& e) { got = "unavailable"; detail = e.what();
  } catch (const inf::RequestCannotTravel& e) { got = "cannot_travel"; detail = e.what();
  } catch (const inf::StoreRefused& e) { got = "refused"; detail = e.what();
  } catch (const inf::StoreForbidden& e) { got = "forbidden"; detail = e.what();
  } catch (const inf::StorageFull& e) { got = "full"; detail = e.what();
  } catch (const std::exception& e) { got = "other"; detail = e.what(); }
  std::printf("%s: %s (%s)\n", name.c_str(), got.c_str(), detail.c_str());
  if (got != row["kind"]) {
   std::fprintf(stderr, "FAIL: %s reads as %s, want %s: %s\n", name.c_str(), got.c_str(), row["kind"].c_str(), detail.c_str());
   ++failures;
  }
 }
 if (ran < rows / 2) { std::fprintf(stderr, "FAIL: %d of %d rows ran\n", ran, rows); ++failures; }
 if (failures) return 1;
 std::printf("chat store: %d of %d store failure rows read as their kind, %d left out\n", ran, rows, rows - ran);
 return 0;
}
} // namespace

// tools_as_lists runs against endpoint, a host and content store: two turns
// of 300 tools of 10 KiB each and one message of 4,096 small parts.
// store_fails sends a chat past one frame through a store that fails one
// call and prints what the caller sees: unavailable, refused,
// cannot-travel, forbidden, full, or accepted, each with its word.
int store_fails(const std::string& endpoint) {
 const inf::ChatStore store(endpoint, storage::Client(endpoint), storage::Writer(endpoint));
 api::RequestV4 r;
 for (int i = 0; i < 1000; ++i) r.content.messages.push_back(text(std::to_string(i) + std::string(2048, 'x')));
 try {
  store.start(r);
  std::puts("accepted");
 } catch (const inf::StoreUnavailable& e) {
  std::printf("unavailable %s\n", e.word.c_str());
 } catch (const inf::RequestCannotTravel& e) {
  std::printf("cannot-travel %s\n", e.why.c_str());
 } catch (const inf::StoreRefused& e) {
  std::printf("refused %s\n", e.word.c_str());
 } catch (const inf::StoreForbidden&) {
  std::puts("forbidden");
 } catch (const inf::StorageFull&) {
  std::puts("full");
 } catch (const std::exception& e) {
  std::printf("other %s\n", e.what());
 }
 return 0;
}

int tools_as_lists(const std::string& endpoint) {
 const inf::ChatStore store(endpoint, storage::Client(endpoint), storage::Writer(endpoint));
 api::RequestV4 r;
 for (int i = 0; i < 300; ++i) {
  api::ChatTool t;
  t.name = "tool_" + std::to_string(i);
  t.description = std::string(10240, char('a' + i % 26));
  t.parameters = "{\"type\":\"object\"}";
  r.content.tools.push_back(t);
 }
 api::ChatMessage many; many.role = api::Role::User;
 for (int i = 0; i < 4096; ++i) {
  api::ChatInputPart p; p.kind = api::PartKind::Text; p.text = std::to_string(i) + std::string(300, 'p');
  many.parts.push_back(p);
 }
 r.content.messages.push_back(many);
 r.content.messages.push_back(text("first turn"));
 check(store.start(r).outcome == api::ChatStartOutcome::Accepted, "the first turn starts");
 r.content.messages.push_back(text("second turn"));
 check(store.start(r).outcome == api::ChatStartOutcome::Accepted, "the second turn starts");
 if (failures) return 1;
 std::puts("chat store: tools and a message of many parts travel as lists");
 return 0;
}

// cut_request reads one request in its generated encoding from path, cuts
// it within frame and prints what travels: the tool lists, the message
// lists, the part digests in order, and the number of inline messages.
// The shared file's generated cases name a rule ("messages,tools") in place
// of path: a system message, that many user messages "m<i>", and that many
// tools "t<i>" with an empty description and parameters "{}"; the inline
// fields' bounds keep such a request from any encoding.
api::RequestV4 generated(const std::string& rule) {
 const auto comma = rule.find(',');
 const auto messages = std::stoul(rule.substr(0, comma)), tools = std::stoul(rule.substr(comma + 1));
 api::RequestV4 r;
 r.identity.key = "key-0123456789abcdef";
 r.identity.history_epoch = "epoch";
 r.target.model = "stand-in";
 auto message = [](api::Role role, std::string s) {
  api::ChatMessage m;
  m.role = role;
  api::ChatInputPart p;
  p.kind = api::PartKind::Text;
  p.text = std::move(s);
  m.parts.push_back(std::move(p));
  return m;
 };
 r.content.messages.push_back(message(api::Role::System, "You are a helper."));
 for (std::size_t i = 0; i < messages; ++i) r.content.messages.push_back(message(api::Role::User, "m" + std::to_string(i)));
 for (std::size_t i = 0; i < tools; ++i) {
  api::ChatTool t;
  t.name = "t" + std::to_string(i);
  t.parameters = "{}";
  r.content.tools.push_back(std::move(t));
 }
 return r;
}

int cut_request(const char* frame, const char* path, bool generate) {
 api::RequestV4 r;
 if (generate) {
  r = generated(path);
 } else if (FILE* f = std::fopen(path, "rb")) {
  std::string in;
  char buf[65536];
  for (std::size_t n; (n = std::fread(buf, 1, sizeof buf, f)) > 0;) in.append(buf, n);
  std::fclose(f);
  try {
   r = api::decode_request_v4(in);
  } catch (const std::exception& e) {
   std::printf("{\"error\":\"decode: %s\"}\n", e.what());
   return 0;
  }
 } else {
  std::fprintf(stderr, "cannot read %s\n", path);
  return 2;
 }
 std::map<std::string, cs::Piece> pieces;
 api::RequestV4 sent;
 try {
  sent = inf::ChatStore::cut(r, std::stoul(frame), pieces);
 } catch (const std::exception& e) {
  std::printf("{\"error\":\"%s\"}\n", e.what());
  return 0;
 }
 std::vector<std::string> parts;
 for (const auto& [digest, piece] : pieces) {
  bool list = false;
  for (const auto& d : sent.content.tool_lists) list = list || d == digest;
  for (const auto& d : sent.content.message_lists) list = list || d == digest;
  if (!list) parts.push_back(digest);
 }
 auto array = [](const std::vector<std::string>& v) {
  std::string out = "[";
  for (std::size_t i = 0; i < v.size(); ++i) out += (i ? ",\"" : "\"") + v[i] + "\"";
  return out + "]";
 };
 std::printf("{\"tool_lists\":%s,\"message_lists\":%s,\"part_digests\":%s,\"inline_messages\":%zu}\n", array(sent.content.tool_lists).c_str(),
             array(sent.content.message_lists).c_str(), array(parts).c_str(), sent.content.messages.size());
 return 0;
}

int main(int argc, char** argv) {
 if (argc == 3 && std::string(argv[1]) == "--store-failures") return store_failures(argv[2]);
 if (argc == 3 && std::string(argv[1]) == "--tools") return tools_as_lists(argv[2]);
 if (argc == 3 && std::string(argv[1]) == "--store-fails") return store_fails(argv[2]);
 if (argc == 4 && std::string(argv[1]) == "--cut") return cut_request(argv[2], argv[3], false);
 if (argc == 4 && std::string(argv[1]) == "--cut-generated") return cut_request(argv[2], argv[3], true);
 stuck_offset_ends();
 list_reads_in_slices();
 chat3_spelling();
 cut_edges();
 cancelled_call_returns();
 if (failures) return 1;
 std::puts("chat store: stuck offset, list slices and cancellation passed");
 return 0;
}

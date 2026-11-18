package main

// The engine SDK's serve in C++ (architect ruling 2026-12-12, engine
// interface, rulings 1 and 8; provider kit KIT-EI5). It ships in the base's
// header, which every engine includes: it opens the channel the launcher
// handed the engine in ABSTRACTION_ENGINE, announces the services whose
// handler sets the engine constructed, runs each call on its own thread
// through the service's generated dispatch, and turns the language's streams,
// views and cancellation into frames. Logs stay the engine's stderr lines.

// engineBaseWire is the base every engine serves; its header carries serve.
const engineBaseWire = "abstraction.provider/engine@1"

func servesBase(s *Definition) bool {
	for _, svc := range s.Services {
		if svc.WireName == engineBaseWire {
			return true
		}
	}
	return false
}

// compactCppServeIncludes are the platform headers serve reads its channel
// with.
const compactCppServeIncludes = `#include <atomic>
#include <condition_variable>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <deque>
#include <streambuf>
#include <thread>
#include <abstraction/ipc/constants/rec.h>
#include <abstraction/storage/lend2/rec.h>
#include <oa_model_bytes.h>
#ifdef _WIN32
#ifndef WIN32_LEAN_AND_MEAN
#define WIN32_LEAN_AND_MEAN
#endif
#ifndef NOMINMAX
#define NOMINMAX
#endif
#include <windows.h>
#else
#include <cerrno>
#include <fcntl.h>
#include <unistd.h>
#endif
`

const compactCppServe = `namespace serve_detail {

// kFrameLimit is IPC-F1's frame body limit.
inline constexpr std::size_t kFrameLimit = static_cast<std::size_t>(::abstraction::ipc::constants::kIpcDefaultMaxFrame);

// Channel is the engine's end of its channel (ruling 8): one overlapped pipe
// handle on Windows, named by ABSTRACTION_ENGINE=oa-engine:<H>; elsewhere two
// inherited descriptors, oa-engine:<read>,<write>. Neither is inherited
// further.
class Channel {
public:
#ifdef _WIN32
    explicit Channel(HANDLE h) : h_(h), rd_(CreateEventW(nullptr, TRUE, FALSE, nullptr)), wr_(CreateEventW(nullptr, TRUE, FALSE, nullptr)) {
        SetHandleInformation(h_, HANDLE_FLAG_INHERIT, 0);
    }
    ~Channel() {
        CloseHandle(rd_);
        CloseHandle(wr_);
        CloseHandle(h_);
    }
    bool read(char* p, std::size_t n) { return io(false, p, n, rd_); }
    bool write(const char* p, std::size_t n) { return io(true, const_cast<char*>(p), n, wr_); }

private:
    bool io(bool writing, char* p, std::size_t n, HANDLE event) {
        while (n > 0) {
            OVERLAPPED o{};
            o.hEvent = event;
            ResetEvent(event);
            const DWORD want = static_cast<DWORD>(n < kFrameLimit ? n : kFrameLimit);
            const BOOL ok = writing ? WriteFile(h_, p, want, nullptr, &o) : ReadFile(h_, p, want, nullptr, &o);
            if (!ok && GetLastError() != ERROR_IO_PENDING) return false;
            DWORD done = 0;
            if (!GetOverlappedResult(h_, &o, &done, TRUE) || done == 0) return false;
            p += done;
            n -= done;
        }
        return true;
    }
    HANDLE h_, rd_, wr_;
#else
    Channel(int r, int w) : r_(r), w_(w) {
        fcntl(r_, F_SETFD, FD_CLOEXEC);
        fcntl(w_, F_SETFD, FD_CLOEXEC);
    }
    ~Channel() {
        close(r_);
        close(w_);
    }
    bool read(char* p, std::size_t n) {
        while (n > 0) {
            const ssize_t got = ::read(r_, p, n);
            if (got < 0 && errno == EINTR) continue;
            if (got <= 0) return false;
            p += got;
            n -= static_cast<std::size_t>(got);
        }
        return true;
    }
    bool write(const char* p, std::size_t n) {
        while (n > 0) {
            const ssize_t put = ::write(w_, p, n);
            if (put < 0 && errno == EINTR) continue;
            if (put <= 0) return false;
            p += put;
            n -= static_cast<std::size_t>(put);
        }
        return true;
    }

private:
    int r_, w_;
#endif
};

inline std::unique_ptr<Channel> open_channel() {
    std::string value;
#ifdef _MSC_VER
    char* raw = nullptr;
    std::size_t length = 0;
    if (_dupenv_s(&raw, &length, "ABSTRACTION_ENGINE") == 0 && raw != nullptr) value = raw;
    std::free(raw);
#else
    if (const char* raw = std::getenv("ABSTRACTION_ENGINE")) value = raw;
#endif
    const std::string prefix = "oa-engine:";
    if (value.compare(0, prefix.size(), prefix) != 0) throw std::runtime_error("ABSTRACTION_ENGINE names no oa-engine channel; OA's launcher starts this engine");
    std::string_view rest = std::string_view(value).substr(prefix.size());
#ifdef _WIN32
    const auto h = ::abstraction::engine::detail::integer(rest);
    return std::make_unique<Channel>(reinterpret_cast<HANDLE>(static_cast<std::intptr_t>(h)));
#else
    const auto comma = rest.find(',');
    if (comma == std::string_view::npos) throw std::runtime_error("ABSTRACTION_ENGINE names one descriptor; the channel takes two");
    return std::make_unique<Channel>(static_cast<int>(::abstraction::engine::detail::integer(rest.substr(0, comma))),
                                     static_cast<int>(::abstraction::engine::detail::integer(rest.substr(comma + 1))));
#endif
}

class Server;

// OutBuf is one output stream of a call: each flush, and each full buffer,
// is one chunk frame. A reserved block goes out before the next write.
class OutBuf : public std::streambuf {
public:
    OutBuf(Server& server, std::int64_t request, std::int32_t param) : server_(server), request_(request), param_(param), buf_(kInlineLimit) {
        setp(buf_.data(), buf_.data() + buf_.size());
    }
    ::abstraction::engine::MutableView reserve(std::size_t n) {
        send_pending();
        reserved_.assign(n, '\0');
        return {reinterpret_cast<std::byte*>(reserved_.data()), n};
    }
    bool send_pending();

protected:
    int_type overflow(int_type c) override {
        if (!send_pending()) return traits_type::eof();
        if (!traits_type::eq_int_type(c, traits_type::eof())) {
            *pptr() = traits_type::to_char_type(c);
            pbump(1);
        }
        return traits_type::not_eof(c);
    }
    int sync() override { return send_pending() ? 0 : -1; }

private:
    Server& server_;
    std::int64_t request_;
    std::int32_t param_;
    std::vector<char> buf_;
    std::string reserved_;
};

class Output : public ::abstraction::engine::ReserveStream {
public:
    explicit Output(std::unique_ptr<OutBuf> buf) : ReserveStream(buf.get()), buf_(std::move(buf)) {}
    ::abstraction::engine::MutableView reserve(std::size_t n) override {
        flush();
        return buf_->reserve(n);
    }
    void finish() {
        flush();
        buf_->send_pending();
    }

private:
    std::unique_ptr<OutBuf> buf_;
};

// InBuf is one input stream of a call, fed by the launcher's chunk frames
// until its end frame or the call's cancellation.
class InBuf : public std::streambuf {
public:
    InBuf(const std::atomic<bool>& cancelled, std::function<void()> taken) : cancelled_(cancelled), taken_(std::move(taken)) {}
    void push(std::string chunk) {
        if (chunk.empty()) return;
        std::lock_guard<std::mutex> lock(mu_);
        queue_.push_back(std::move(chunk));
        cv_.notify_all();
    }
    void finish() {
        std::lock_guard<std::mutex> lock(mu_);
        ended_ = true;
        cv_.notify_all();
    }
    void wake() {
        std::lock_guard<std::mutex> lock(mu_);
        cv_.notify_all();
    }
    bool next(std::string& chunk) {
        std::unique_lock<std::mutex> lock(mu_);
        cv_.wait(lock, [this] { return !queue_.empty() || ended_ || cancelled_.load(); });
        if (queue_.empty() || cancelled_.load()) return false;
        chunk = std::move(queue_.front());
        queue_.pop_front();
        lock.unlock();
        taken_();
        return true;
    }

protected:
    int_type underflow() override {
        if (!next(current_)) return traits_type::eof();
        setg(current_.data(), current_.data(), current_.data() + current_.size());
        return traits_type::to_int_type(current_[0]);
    }

private:
    const std::atomic<bool>& cancelled_;
    std::function<void()> taken_;
    std::mutex mu_;
    std::condition_variable cv_;
    std::deque<std::string> queue_;
    bool ended_ = false;
    std::string current_;
};

struct Input {
    Input(const std::atomic<bool>& cancelled, std::function<void()> taken) : buf(cancelled, std::move(taken)), stream(&buf) {}
    InBuf buf;
    std::istream stream;
};

// Call is one running call: the frame that started it, its streams, its
// loans and its cancellation.
class Call : public ::abstraction::engine::Invocation, public ::abstraction::engine::Cancellation {
public:
    Call(Server& server, Frame frame) : server_(server), frame_(std::move(frame)) {}
    std::int64_t id() const { return frame_.request; }
    const Frame& frame() const { return frame_; }
    const std::string& method() const override { return frame_.method; }
    std::vector<std::string_view> values(int param) const override {
        std::vector<std::string_view> out;
        for (const auto& a : frame_.args) {
            if (a.param == param) out.emplace_back(reinterpret_cast<const char*>(a.value.data()), a.value.size());
        }
        return out;
    }
    std::istream& in(int param) override { return input(param).stream; }
    bool next_record(int param, std::string& record) override { return input(param).buf.next(record); }
    bool put_record(int param, const std::string& record) override;
    std::ostream& out(int param) override { return output(param); }
    ::abstraction::engine::ReserveStream& reserve(int param) override { return output(param); }
    ::abstraction::engine::Model model(int param) override {
        namespace loan = ::abstraction::storage::lend2;
        const auto handle = ::abstraction::engine::detail::integer(::abstraction::engine::detail::one(*this, param));
        auto received = std::make_shared<loan::ReceivedLoan>(loan::receive_loan(handle, *oa_handles_ops()));
        ::abstraction::engine::Model m;
        for (const auto& p : received->document().parts) {
            if (!(p.delivery == loan::Delivery::Mapping)) continue;
            if (auto r = received->mapped(p.role)) m.parts.push_back({p.role, {static_cast<const std::byte*>(r->data), static_cast<std::size_t>(r->size)}});
        }
        std::lock_guard<std::mutex> lock(mu_);
        loans_.push_back(std::move(received));
        return m;
    }
    void event(const std::string& record) override;
    void taken(int param);
    const ::abstraction::engine::Cancellation& cancellation() const override { return *this; }
    bool cancelled() const override { return cancelled_.load(); }

    void cancel() {
        cancelled_ = true;
        std::lock_guard<std::mutex> lock(mu_);
        for (auto& [_, i] : ins_) i->buf.wake();
    }
    Input& input(int param) {
        std::lock_guard<std::mutex> lock(mu_);
        auto& slot = ins_[param];
        if (!slot) slot = std::make_unique<Input>(cancelled_, [this, param] { taken(param); });
        return *slot;
    }
    void finish_outputs() {
        std::lock_guard<std::mutex> lock(mu_);
        for (auto& [_, o] : outs_) o->finish();
    }
    std::vector<std::shared_ptr<::abstraction::storage::lend2::ReceivedLoan>> take_loans() {
        std::lock_guard<std::mutex> lock(mu_);
        return std::move(loans_);
    }

private:
    Output& output(int param) {
        std::lock_guard<std::mutex> lock(mu_);
        auto& slot = outs_[param];
        if (!slot) slot = std::make_unique<Output>(std::make_unique<OutBuf>(server_, frame_.request, param));
        return *slot;
    }

    Server& server_;
    Frame frame_;
    std::atomic<bool> cancelled_{false};
    std::mutex mu_;
    std::map<int, std::unique_ptr<Input>> ins_;
    std::map<int, std::unique_ptr<Output>> outs_;
    std::vector<std::shared_ptr<::abstraction::storage::lend2::ReceivedLoan>> loans_;
};

inline std::string clipped(std::string s) {
    if (s.size() <= 512) return s;
    std::size_t n = 512;
    while (n > 0 && (static_cast<unsigned char>(s[n]) & 0xC0) == 0x80) --n;
    s.resize(n);
    return s;
}

class Server {
public:
    explicit Server(std::unique_ptr<Channel> channel) : channel_(std::move(channel)) {}

    bool send(const Frame& f) {
        std::string out;
        append_frame(out, f);
        std::lock_guard<std::mutex> lock(write_);
        if (!broken_ && !channel_->write(out.data(), out.size())) broken_ = true;
        return !broken_;
    }

    void chunk(std::int64_t request, std::int32_t param, const char* p, std::size_t n) {
        while (n > 0) {
            const std::size_t take = n < static_cast<std::size_t>(kInlineLimit) ? n : static_cast<std::size_t>(kInlineLimit);
            Frame f;
            f.kind = FrameKind::Chunk;
            f.request = request;
            f.param = param;
            f.bytes.assign(p, p + take);
            send(f);
            p += take;
            n -= take;
        }
    }

    int run() {
        Frame ready;
        ready.kind = FrameKind::Ready;
        {
            auto& r = ::abstraction::engine::detail::registry();
            std::lock_guard<std::mutex> lock(r.mu);
            for (const auto& [wire, _] : r.services) {
                ServiceState state;
                state.contract = wire;
                state.readiness = ServiceReadiness::Ready;
                ready.services.push_back(std::move(state));
            }
        }
        ServiceState flow;
        flow.contract = kFlowService;
        flow.readiness = ServiceReadiness::Ready;
        ready.services.push_back(std::move(flow));
        send(ready);
        std::string head(4, '\0'), body;
        while (channel_->read(&head[0], 4)) {
            std::size_t n = 0;
            try {
                n = frame_length(head, kFrameLimit);
            } catch (const Refusal&) {
                break;
            }
            body.resize(n);
            if (n > 0 && !channel_->read(&body[0], n)) break;
            Frame f;
            try {
                decode(body, f);
            } catch (const Refusal&) {
                continue;
            }
            if (f.kind == FrameKind::Call) {
                start(std::move(f));
                continue;
            }
            if (f.kind == FrameKind::Credit && f.request == 0) {
                credits_ = true;
                continue;
            }
            auto c = find(f.request);
            if (!c) continue;
            if (f.kind == FrameKind::Chunk && f.param) c->input(*f.param).buf.push(std::string(f.bytes.begin(), f.bytes.end()));
            if (f.kind == FrameKind::End && f.param) c->input(*f.param).buf.finish();
            if (f.kind == FrameKind::Cancel) c->cancel();
        }
        // The launcher is gone: cancel every running call and wait for its
        // handler to return.
        std::unique_lock<std::mutex> lock(mu_);
        for (auto& [_, c] : calls_) c->cancel();
        idle_.wait(lock, [this] { return calls_.empty(); });
        return 0;
    }

private:
    std::shared_ptr<Call> find(std::int64_t request) {
        std::lock_guard<std::mutex> lock(mu_);
        auto it = calls_.find(request);
        return it == calls_.end() ? nullptr : it->second;
    }

    // The key a lent model is held under from its load until its unload.
    static std::string held_key(const Call& c) {
        const auto v = ::abstraction::engine::detail::one(c, 1);
        if (c.method() == "load" || c.method() == "unload") {
            if (c.method() == "unload") return std::string(v);
            Load l;
            decode(v, l);
            return l.model;
        }
        if (c.method() == "load_adapter") {
            LoadAdapter l;
            decode(v, l);
            return l.model + "\n" + l.adapter;
        }
        return std::string(v) + "\n" + std::string(::abstraction::engine::detail::one(c, 2));
    }

    // hold keeps the loans a finished load received until the model's unload
    // returns; an unload releases them, and a load that ended without its
    // result releases its own before Done (KIT-EI2).
    void hold(Call& c, bool finished) {
        auto loans = c.take_loans();
        const bool base = c.frame().service == kEngineService;
        if (!base || !finished) return;
        try {
            std::lock_guard<std::mutex> lock(mu_);
            if (c.method() == "load" || c.method() == "load_adapter") {
                if (!loans.empty()) held_[held_key(c)] = std::move(loans);
            } else if (c.method() == "unload") {
                const std::string model = held_key(c);
                for (auto it = held_.begin(); it != held_.end();) {
                    it = (it->first == model || it->first.compare(0, model.size() + 1, model + "\n") == 0) ? held_.erase(it) : std::next(it);
                }
            } else if (c.method() == "unload_adapter") {
                held_.erase(held_key(c));
            }
        } catch (const std::exception&) {
        }
    }

    void start(Frame f) {
        ::abstraction::engine::Dispatch d;
        {
            auto& r = ::abstraction::engine::detail::registry();
            std::lock_guard<std::mutex> lock(r.mu);
            auto it = r.services.find(f.service);
            if (it != r.services.end()) d = it->second.second;
        }
        auto c = std::make_shared<Call>(*this, std::move(f));
        {
            std::lock_guard<std::mutex> lock(mu_);
            calls_[c->id()] = c;
        }
        std::thread([this, c, d] {
            Frame reply;
            reply.kind = FrameKind::Reply;
            reply.request = c->id();
            Done done;
            done.reason = DoneReason::Finished;
            bool result = false;
            try {
                if (!d) throw ::abstraction::engine::Unsupported(c->frame().service);
                if (auto r = d(*c)) {
                    reply.bytes.assign(r->begin(), r->end());
                    result = true;
                }
                if (c->cancelled()) done.reason = DoneReason::Cancelled;
            } catch (const ::abstraction::engine::Unsupported& e) {
                done.reason = DoneReason::Unsupported;
                done.detail = clipped(std::string("unsupported: ") + e.what());
            } catch (const std::exception& e) {
                done.reason = c->cancelled() ? DoneReason::Cancelled : DoneReason::Failed;
                done.detail = clipped(e.what());
            }
            c->finish_outputs();
            hold(*c, done.reason == DoneReason::Finished);
            if (!result || done.reason != DoneReason::Finished) reply.done = done;
            send(reply);
            std::lock_guard<std::mutex> lock(mu_);
            calls_.erase(c->id());
            idle_.notify_all();
        }).detach();
    }

public:
    // credit tells a launcher that asked for credits that the handler took
    // one chunk of param, so the launcher may send one more.
    void credit(std::int64_t request, std::int32_t param) {
        if (!credits_.load()) return;
        Frame f;
        f.kind = FrameKind::Credit;
        f.request = request;
        f.param = param;
        send(f);
    }

private:
    std::unique_ptr<Channel> channel_;
    std::atomic<bool> credits_{false};
    std::mutex write_;
    bool broken_ = false;
    std::mutex mu_;
    std::condition_variable idle_;
    std::map<std::int64_t, std::shared_ptr<Call>> calls_;
    std::map<std::string, std::vector<std::shared_ptr<::abstraction::storage::lend2::ReceivedLoan>>> held_;
};

inline bool OutBuf::send_pending() {
    if (!reserved_.empty()) {
        server_.chunk(request_, param_, reserved_.data(), reserved_.size());
        reserved_.clear();
    }
    const std::size_t n = static_cast<std::size_t>(pptr() - pbase());
    if (n > 0) server_.chunk(request_, param_, pbase(), n);
    setp(buf_.data(), buf_.data() + buf_.size());
    return true;
}

// put_record sends one record of an output record stream as one chunk
// frame. The channel's write waits while the launcher reads behind, so a
// slow reader slows the handler.
inline bool Call::put_record(int param, const std::string& record) {
    if (cancelled_.load()) return false;
    const std::size_t budget = kFrameLimit - static_cast<std::size_t>(kFrameReserve);
    if (record.size() > budget) throw std::length_error("a record of " + std::to_string(record.size()) + " bytes is past one frame's " + std::to_string(budget));
    Frame f;
    f.kind = FrameKind::Chunk;
    f.request = frame_.request;
    f.param = param;
    f.bytes.assign(record.begin(), record.end());
    return server_.send(f) && !cancelled_.load();
}

inline void Call::taken(int param) { server_.credit(frame_.request, param); }

inline void Call::event(const std::string& record) {
    Frame f;
    f.kind = FrameKind::Event;
    f.request = frame_.request;
    f.bytes.assign(record.begin(), record.end());
    server_.send(f);
}

inline std::atomic<Server*>& current() {
    static std::atomic<Server*> server{nullptr};
    return server;
}

}  // namespace serve_detail

// report tells the launcher of a failure beneath every request, such as a
// lost device (KIT-P4). Any thread may call it; outside serve it is dropped.
inline void report(const Fault& fault) {
    if (auto* s = serve_detail::current().load()) {
        Frame f;
        f.kind = FrameKind::Fault;
        f.fault = fault;
        s->send(f);
    }
}

// serve serves every handler set the engine constructed until its launcher
// closes the channel, then returns 0; it returns 2, with one stderr line,
// when the launcher handed no channel. engine names the object whose
// handlers are served.
template <class Engine>
int serve(Engine& engine) {
    (void)engine;
    try {
        serve_detail::Server server(serve_detail::open_channel());
        serve_detail::current() = &server;
        const int rc = server.run();
        serve_detail::current() = nullptr;
        return rc;
    } catch (const std::exception& e) {
        std::fprintf(stderr, "engine: %s\n", e.what());
        return 2;
    }
}

`

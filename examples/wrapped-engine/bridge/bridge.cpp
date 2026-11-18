// The engine program of a package that wraps a separate program. It answers
// abstraction.inference/embed@1 on the channel its launcher passes as
// --endpoint oa-endpoint:<N>, and asks wordprint.exe beside it, a console
// program with a line protocol of its own, for every vector. wordprint.exe
// receives its two pipes and standard error, never the channel. The bridge
// opens no port.
#include <abstraction/ipc/receiver.hpp>
#include <abstraction/inference/api/rec.h>

#include <windows.h>

#include <cstdio>
#include <cstring>
#include <memory>
#include <mutex>
#include <sstream>
#include <stdexcept>
#include <string>
#include <vector>

namespace api = abstraction::inference::api;

namespace {
constexpr const char* kProgram = "wordprint-bridge";
#ifndef ENGINE_VERSION
#error "build with /DENGINE_VERSION=\"X.Y.Z\", the version in oa-engine.json"
#endif
// One reply holds at most this many numbers, all vectors together.
constexpr std::size_t kMaxValues = 131072;

std::wstring wide(const std::string& s) {
    std::wstring out(static_cast<std::size_t>(MultiByteToWideChar(CP_ACP, 0, s.data(), static_cast<int>(s.size()), nullptr, 0)), L'\0');
    MultiByteToWideChar(CP_ACP, 0, s.data(), static_cast<int>(s.size()), &out[0], static_cast<int>(out.size()));
    return out;
}

// The standard base64 of the vector's little-endian float32 values.
std::string base64(const std::vector<float>& v) {
    static const char* set = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
    std::vector<unsigned char> b(v.size() * 4);
    std::memcpy(b.data(), v.data(), b.size());
    std::string out;
    for (std::size_t i = 0; i < b.size(); i += 3) {
        const std::size_t left = b.size() - i;
        const unsigned n = (b[i] << 16) | (left > 1 ? b[i + 1] << 8 : 0) | (left > 2 ? b[i + 2] : 0);
        out += set[n >> 18];
        out += set[(n >> 12) & 63];
        out += left > 1 ? set[(n >> 6) & 63] : '=';
        out += left > 2 ? set[n & 63] : '=';
    }
    return out;
}

// Child is a running wordprint.exe. One request is on its pipes at a time.
class Child {
public:
    explicit Child(const std::string& folder) {
        SECURITY_ATTRIBUTES inherit{sizeof inherit, nullptr, TRUE};
        HANDLE in = nullptr, out = nullptr;
        if (!CreatePipe(&in, &to_, &inherit, 0) || !CreatePipe(&from_, &out, &inherit, 0)) fail("no pipe");
        SetHandleInformation(to_, HANDLE_FLAG_INHERIT, 0);
        SetHandleInformation(from_, HANDLE_FLAG_INHERIT, 0);
        // The child receives these handles alone, never the endpoint.
        HANDLE own = GetCurrentProcess(), err = nullptr;
        DuplicateHandle(own, GetStdHandle(STD_ERROR_HANDLE), own, &err, 0, TRUE, DUPLICATE_SAME_ACCESS);
        HANDLE given[3] = {in, out, err};
        STARTUPINFOEXW start{};
        start.StartupInfo = {sizeof start};
        start.StartupInfo.dwFlags = STARTF_USESTDHANDLES;
        start.StartupInfo.hStdInput = in;
        start.StartupInfo.hStdOutput = out;
        start.StartupInfo.hStdError = err;
        SIZE_T size = 0;
        InitializeProcThreadAttributeList(nullptr, 1, 0, &size);
        std::vector<char> room(size);
        start.lpAttributeList = reinterpret_cast<LPPROC_THREAD_ATTRIBUTE_LIST>(room.data());
        InitializeProcThreadAttributeList(start.lpAttributeList, 1, 0, &size);
        UpdateProcThreadAttribute(start.lpAttributeList, 0, PROC_THREAD_ATTRIBUTE_HANDLE_LIST, given,
                                  (err ? 3 : 2) * sizeof(HANDLE), nullptr, nullptr);
        std::wstring line = L"\"" + wide(folder + "wordprint.exe") + L"\" \"" + wide(folder + "wordprint-en.wpm") + L"\"";
        PROCESS_INFORMATION started{};
        const BOOL ok = CreateProcessW(nullptr, &line[0], nullptr, nullptr, TRUE, CREATE_NO_WINDOW | EXTENDED_STARTUPINFO_PRESENT,
                                       nullptr, nullptr, &start.StartupInfo, &started);
        const DWORD error = GetLastError();
        DeleteProcThreadAttributeList(start.lpAttributeList);
        for (HANDLE h : given)
            if (h) CloseHandle(h);
        if (!ok) fail("wordprint.exe did not start: error " + std::to_string(error));
        CloseHandle(started.hThread);
        CloseHandle(started.hProcess);
        try {
            std::istringstream hello(line_());
            std::string word;
            while (hello >> word)
                if (word == "dimensions") hello >> dimensions;
        } catch (...) {
            close();
            throw;
        }
        if (dimensions == 0) fail("wordprint.exe named no dimensions");
    }
    ~Child() { close(); }
    Child(const Child&) = delete;
    Child& operator=(const Child&) = delete;

    std::vector<float> embed(const std::string& text, std::int64_t& tokens) {
        const std::string request = "EMBED " + std::to_string(text.size()) + "\n" + text;
        for (std::size_t at = 0; at < request.size();) {
            DWORD sent = 0;
            if (!WriteFile(to_, request.data() + at, static_cast<DWORD>(request.size() - at), &sent, nullptr)) throw std::runtime_error("wordprint.exe ended");
            at += sent;
        }
        const std::string reply = line_();
        std::istringstream in(reply);
        std::string word;
        std::int64_t counted = 0;
        std::vector<float> v(dimensions);
        in >> word >> counted;
        for (float& x : v) in >> x;
        if (word != "OK" || !in) throw std::runtime_error("wordprint.exe answered: " + reply.substr(0, 200));
        tokens += counted;
        return v;
    }
    std::size_t dimensions = 0;

private:
    [[noreturn]] void fail(const std::string& why) {
        close();
        throw std::runtime_error(why);
    }
    void close() {
        // The end of its input ends the child.
        for (HANDLE* h : {&to_, &from_})
            if (*h) CloseHandle(*h), *h = nullptr;
    }
    std::string line_() {
        for (;;) {
            if (const std::size_t end = read_.find('\n'); end != std::string::npos) {
                std::string line = read_.substr(0, end);
                read_.erase(0, end + 1);
                return line;
            }
            char some[8192];
            DWORD n = 0;
            if (!ReadFile(from_, some, sizeof some, &n, nullptr) || n == 0) throw std::runtime_error("wordprint.exe ended");
            read_.append(some, n);
        }
    }
    HANDLE to_ = nullptr, from_ = nullptr;
    std::string read_;
};

class Embedder : public api::Embedder {
public:
    explicit Embedder(std::string folder) : folder_(std::move(folder)), child_(std::make_unique<Child>(folder_)) {}

    api::Embeddings embed(const api::EmbedRequest& request) override {
        if (request.inputs.empty()) return ended(api::EmbedOutcome::Invalid, "inputs");
        std::lock_guard<std::mutex> lock(mu_);
        try {
            if (!child_) child_ = std::make_unique<Child>(folder_);
            const std::size_t dimensions = child_->dimensions;
            if (request.dimensions != 0 && request.dimensions != static_cast<std::int64_t>(dimensions))
                return ended(api::EmbedOutcome::Unavailable, "upstream:dimensions");
            if (request.inputs.size() * dimensions > kMaxValues) return ended(api::EmbedOutcome::Unavailable, "upstream:too_large");
            api::Embeddings reply = ended(api::EmbedOutcome::Completed, "");
            for (const std::string& text : request.inputs) reply.vectors.push_back(base64(child_->embed(text, reply.usage.input)));
            reply.dimensions = static_cast<std::int64_t>(dimensions);
            reply.host = kProgram;
            reply.model = request.model;
            return reply;
        } catch (const std::exception& e) {
            std::fprintf(stderr, "%s: %s\n", kProgram, e.what());
            child_.reset();  // the next call starts a new one
            return ended(api::EmbedOutcome::Unavailable, "engine:stopped");
        }
    }

private:
    static api::Embeddings ended(api::EmbedOutcome outcome, const char* reason) {
        api::Embeddings reply;
        reply.outcome = outcome;
        reply.reason = reason;
        return reply;
    }
    const std::string folder_;
    std::mutex mu_;
    std::unique_ptr<Child> child_;
};
}  // namespace

int main(int argc, char** argv) {
    if (argc != 3 || std::strcmp(argv[1], "--endpoint") != 0) {
        std::fprintf(stderr, "usage: wordprint-bridge --endpoint oa-endpoint:<N>\n");
        return 2;
    }
    const std::string self = argv[0];
    try {
        abstraction::ipc::ReceiverOptions options;
        options.log = [](const std::string& line) { std::fprintf(stderr, "%s\n", line.c_str()); };
        options.capabilities = abstraction::ipc::kCapabilityTimeout;
        abstraction::ipc::Receiver receiver(argv[2], options);
        Embedder embedder(self.substr(0, self.find_last_of("\\/") + 1));
        api::EmbedderDispatcher dispatcher(embedder);
        abstraction::ipc::ReceiverHandlers handlers;
        handlers.watched = [&](std::string_view frame, const std::atomic<bool>& closed) -> std::string {
            const std::string service = api::detail::service_payload(frame).service;
            if (service == api::kEndpointContract || service == api::kEndpointV2Contract)
                return api::describe_endpoint(frame, kProgram, ENGINE_VERSION, dispatcher);
            return dispatcher.exchange_frame(frame, &closed);
        };
        receiver.serve(handlers);
    } catch (const std::exception& e) {
        std::fprintf(stderr, "%s: %s\n", kProgram, e.what());
        return 3;
    }
    return 0;
}

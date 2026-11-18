// llama-oa-engine: OA's llama.cpp engine (designs/0.9.0/engine-adoption.md
// 3.2 and 3.9; adopters/llamacpp/README.md, "The OA IPC engine").
//
// It serves abstraction.inference/chat@3, embed@1 and preload@1 over OA IPC on
// the endpoint its launcher passes as --endpoint oa-endpoint:<N>, through the
// generated dispatchers and abstraction/ipc/receiver.hpp. Its model is
// --model: oa-loan:<N>, a model lent by OA's model residency, or a GGUF path
// for development. It opens no port, writes no file and logs to standard
// error.
//
// The engine answers endpoint Describe from its first connection and lists
// the three contracts ready once the model has loaded. One worker thread runs
// chat generations in admission order on one sequence, reusing the evaluated
// prefix the previous request left in the KV cache. Preload evaluates a
// prefix there; embed runs on its own context, made at its first call.
#include <abstraction/ipc/receiver.hpp>
#include <abstraction/inference/api/rec.h>

#include "chat.h"
#include "common.h"
#include "ggml-backend.h"
#include "llama.h"

#include <algorithm>
#include <atomic>
#include <chrono>
#include <cmath>
#include <condition_variable>
#include <cstdint>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <deque>
#include <map>
#include <memory>
#include <mutex>
#include <random>
#include <string>
#include <thread>
#include <vector>

#ifdef _WIN32
#include <io.h>
#else
#include <unistd.h>
#endif

namespace api = abstraction::inference::api;
using Clock = std::chrono::steady_clock;

namespace {
constexpr const char* kProgram = "llama-oa-engine";
constexpr const char* kVersion = "b10825";
constexpr std::int64_t kRetentionMs = 60000;
// chat@3's unobserved lifetime: accepted work nobody observes for this long
// is cancelled (ChatPage doc).
constexpr std::int64_t kIdleMs = 10000;
constexpr std::size_t kKeptOperations = 64, kQueueLimit = 16;
constexpr std::size_t kMaxEmbedInputs = 64, kMaxEmbedInputBytes = 32768, kMaxEmbedValues = 131072;

struct Options {
    std::string endpoint, model;
    int ctx_size = 8192, gpu_layers = -1, threads = 0, batch = 2048, ubatch = 512, embed_size = 4096;
    bool verbose = false;
};

void log_line(const std::string& line) { std::fprintf(stderr, "%s: %s\n", kProgram, line.c_str()); }

// history_epoch is this process's chat@3 history epoch: 128 random bits, new
// at every start.
std::string history_epoch() {
    std::random_device random;
    std::string out;
    const char* hex = "0123456789abcdef";
    for (int i = 0; i < 4; ++i) {
        const std::uint32_t word = random();
        for (int shift = 28; shift >= 0; shift -= 4) out.push_back(hex[(word >> shift) & 0xf]);
    }
    return out;
}

// utf8_boundary is the largest m <= n at which s[0:m] ends on a whole UTF-8
// character, so a text append never splits one.
std::size_t utf8_boundary(const std::string& s, std::size_t n) {
    for (std::size_t back = 0; back < 4 && back < n; ++back) {
        const auto c = static_cast<unsigned char>(s[n - 1 - back]);
        if ((c & 0xC0) == 0x80) continue;
        const std::size_t need = c < 0x80 ? 1 : (c >> 5) == 6 ? 2 : (c >> 4) == 14 ? 3 : (c >> 3) == 30 ? 4 : 1;
        return back + 1 >= need ? n : n - 1 - back;
    }
    return n;
}

// valid_utf8 replaces every byte that starts no well-formed UTF-8 sequence
// with U+FFFD; the wire carries valid UTF-8 text only.
std::string valid_utf8(const std::string& s) {
    std::string out;
    out.reserve(s.size());
    for (std::size_t i = 0; i < s.size();) {
        const auto c = static_cast<unsigned char>(s[i]);
        std::size_t need = c < 0x80 ? 1 : (c >> 5) == 6 ? 2 : (c >> 4) == 14 ? 3 : (c >> 3) == 30 ? 4 : 0;
        bool ok = need != 0 && i + need <= s.size();
        for (std::size_t k = 1; ok && k < need; ++k) ok = (static_cast<unsigned char>(s[i + k]) & 0xC0) == 0x80;
        if (ok && need > 1) {
            std::uint32_t cp = c & (0xFF >> (need + 1));
            for (std::size_t k = 1; k < need; ++k) cp = (cp << 6) | (static_cast<unsigned char>(s[i + k]) & 0x3F);
            ok = cp >= (need == 2 ? 0x80u : need == 3 ? 0x800u : 0x10000u) && cp <= 0x10FFFF && (cp < 0xD800 || cp > 0xDFFF);
        }
        if (ok) {
            out.append(s, i, need);
            i += need;
        } else {
            out += "\xEF\xBF\xBD";
            ++i;
        }
    }
    return out;
}

std::string base64(const std::uint8_t* data, std::size_t n) {
    static const char* table = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
    std::string out;
    out.reserve((n + 2) / 3 * 4);
    for (std::size_t i = 0; i < n; i += 3) {
        const std::uint32_t v = (std::uint32_t(data[i]) << 16) | (i + 1 < n ? std::uint32_t(data[i + 1]) << 8 : 0) |
                                (i + 2 < n ? std::uint32_t(data[i + 2]) : 0);
        out.push_back(table[(v >> 18) & 63]);
        out.push_back(table[(v >> 12) & 63]);
        out.push_back(i + 1 < n ? table[(v >> 6) & 63] : '=');
        out.push_back(i + 2 < n ? table[v & 63] : '=');
    }
    return out;
}

const char* role_word(api::Role role) {
    switch (role) {
        case api::Role::System: return "system";
        case api::Role::User: return "user";
        case api::Role::Assistant: return "assistant";
        case api::Role::Tool: return "tool";
    }
    return "user";
}

// Message is one turn as the model's chat template reads it, from either
// chat@3's ChatMessage or chat@1's Message (preload@1).
template <class Part>
bool add_message(std::vector<common_chat_msg>& out, api::Role role, const std::vector<Part>& parts, std::string& unsupported) {
    common_chat_msg msg;
    msg.role = role_word(role);
    for (const auto& p : parts) {
        switch (p.kind) {
            case api::PartKind::Text: msg.content += p.text; break;
            case api::PartKind::ToolCall: msg.tool_calls.push_back({p.name, p.arguments, p.call_id}); break;
            case api::PartKind::ToolResult:
                msg.role = "tool";
                msg.tool_call_id = p.call_id;
                msg.content += p.text;
                break;
            default: unsupported = "image"; return false;
        }
    }
    out.push_back(std::move(msg));
    return true;
}

// The page rule of chat@3: from cursor, at most max_deltas events within
// max_bytes of their encoding, a larger first event alone.
std::vector<api::ChatEvent> page(const std::vector<api::ChatEvent>& events, std::int64_t cursor, std::int64_t max_deltas, std::int64_t max_bytes) {
    std::vector<api::ChatEvent> out;
    std::int64_t bytes = 0;
    for (auto i = static_cast<std::size_t>(cursor); i < events.size() && static_cast<std::int64_t>(out.size()) < max_deltas; ++i) {
        bytes += static_cast<std::int64_t>((events[i].part ? events[i].part->text.size() : 0) + 128);
        if (!out.empty() && bytes > max_bytes) break;
        out.push_back(events[i]);
    }
    return out;
}

// ChatOp is one accepted chat@3 request and its events.
struct ChatOp {
    std::string id, idempotency, body;
    api::RequestV3 request;
    api::ChatAdmission admission;
    std::vector<api::ChatEvent> events;
    bool ended = false, cancel = false;
    api::ChatResultOutcome outcome = api::ChatResultOutcome::Completed;
    Clock::time_point observed = Clock::now();
    // observers are the Observe calls waiting on this op now; an op with a
    // waiting observer is observed.
    int observers = 0;
};

enum class Eval { Done, Stopped, Failed };

class Engine : public api::ChatV3, public api::Embedder, public api::Preloader {
public:
    explicit Engine(Options options) : options_(std::move(options)) {}

    // ready is the readiness each dispatcher reports to endpoint Describe.
    std::pair<bool, std::string> ready() {
        std::lock_guard<std::mutex> lock(mu_);
        return {state_ == State::Ready, "model:loading"};
    }

    // load reads the model and makes the chat context, then starts the
    // generation worker. A load that fails ends the process: an engine with
    // no model serves nothing.
    void load() {
        const auto started = Clock::now();
        llama_model_params mp = llama_model_default_params();
        mp.n_gpu_layers = options_.gpu_layers;
        model_ = llama_model_load_from_file(options_.model.c_str(), mp);
        if (!model_) fail("the model did not load");
        vocab_ = llama_model_get_vocab(model_);
        if (llama_model_has_decoder(model_)) {
            llama_context_params cp = llama_context_default_params();
            cp.n_ctx = static_cast<std::uint32_t>(options_.ctx_size);
            cp.n_batch = static_cast<std::uint32_t>(options_.batch);
            cp.n_ubatch = static_cast<std::uint32_t>(std::min(options_.ubatch, options_.batch));
            cp.n_seq_max = 1;
            cp.no_perf = true;
            if (options_.threads > 0) cp.n_threads = cp.n_threads_batch = options_.threads;
            ctx_ = llama_init_from_model(model_, cp);
            if (!ctx_) fail("the chat context was not made");
            try {
                templates_ = common_chat_templates_init(model_, "");
            } catch (const std::exception& e) {
                log_line(std::string("the model's chat template does not parse (") + e.what() + "); using chatml");
                templates_ = common_chat_templates_init(model_, "chatml");
            }
        }
        {
            std::lock_guard<std::mutex> lock(mu_);
            state_ = State::Ready;
        }
        changed_.notify_all();
        log_line("ready in " + std::to_string(std::chrono::duration_cast<std::chrono::milliseconds>(Clock::now() - started).count()) + " ms");
        if (ctx_) std::thread([this] { work(); }).detach();
    }

    // --- chat@3 ----------------------------------------------------------

    api::ChatHistoryRead get_history_window() override {
        api::ChatHistoryRead read;
        read.outcome = api::ChatHistoryOutcome::Available;
        abstraction::job::acceptance::HistoryWindow window;
        window.logical_owner = kProgram;
        window.history_epoch = epoch_;
        window.minimum_retention_ms = kRetentionMs;
        window.result_retention_ms = kRetentionMs;
        read.window = window;
        return read;
    }

    api::ChatAdmission start(const api::RequestV3& request) override {
        auto refuse = [](api::ChatStartOutcome outcome, std::string reason) {
            api::ChatAdmission a;
            a.outcome = outcome;
            a.reason = std::move(reason);
            return a;
        };
        if (request.identity.history_epoch != epoch_) return refuse(api::ChatStartOutcome::Unknown, "history_epoch");
        if (!request.target.selection_policy.empty()) return refuse(api::ChatStartOutcome::Unavailable, "selection:unavailable");
        if (!request.model_ref.empty()) return refuse(api::ChatStartOutcome::Unsupported, "model_ref");
        const auto& content = request.content;
        if (content.messages.empty()) return refuse(api::ChatStartOutcome::Invalid, "messages");
        if (!content.tools.empty()) return refuse(api::ChatStartOutcome::Unsupported, "tools");
        if (!content.required_extensions.empty()) return refuse(api::ChatStartOutcome::Unsupported, "extension:" + content.required_extensions.front());
        if (content.options && !content.options->json_schema.empty()) return refuse(api::ChatStartOutcome::Unsupported, "json_schema");
        for (const auto& m : content.messages)
            for (const auto& p : m.parts)
                if (p.kind == api::PartKind::Image) return refuse(api::ChatStartOutcome::Unsupported, "image");

        api::RequestV3 unbound = request;
        unbound.identity = {};
        std::string body;
        try {
            api::detail::enc_request_v3(body, unbound, 0);
        } catch (const std::exception&) {
            return refuse(api::ChatStartOutcome::Invalid, "request");
        }
        const std::string idempotency = request.identity.key + "\n" + std::to_string(request.identity.attempt);

        std::lock_guard<std::mutex> lock(mu_);
        if (state_ == State::Ready && !ctx_) return refuse(api::ChatStartOutcome::Unsupported, "model:embedding");
        if (auto it = by_key_.find(idempotency); it != by_key_.end()) {
            if (auto op = find_locked(it->second)) {
                if (op->body != body) return refuse(api::ChatStartOutcome::Conflict, "body");
                return op->admission;
            }
        }
        if (queue_.size() >= kQueueLimit) {
            auto a = refuse(api::ChatStartOutcome::Exhausted, "engine:busy");
            a.retry_after_ms = 1000;
            return a;
        }
        auto op = std::make_shared<ChatOp>();
        op->id = "chat-" + std::to_string(++next_);
        op->idempotency = idempotency;
        op->body = std::move(body);
        op->request = request;
        auto& a = op->admission;
        a.outcome = api::ChatStartOutcome::Accepted;
        a.request = op->id;
        a.server = kProgram;
        a.model = request.target.model.empty() ? kProgram : request.target.model;
        a.retention_ms = kRetentionMs;
        a.idle_ms = kIdleMs;
        a.retained_deltas = static_cast<std::int64_t>(options_.ctx_size) + 4;
        ops_[op->id] = op;
        by_key_[idempotency] = op->id;
        order_.push_back(op->id);
        while (order_.size() > kKeptOperations) {
            auto old = ops_.find(order_.front());
            if (old != ops_.end()) {
                by_key_.erase(old->second->idempotency);
                ops_.erase(old);
            }
            order_.pop_front();
        }
        queue_.push_back(op);
        used_ = true;
        changed_.notify_all();
        return a;
    }

    api::ChatPage observe(const std::string& request, const std::int64_t& cursor, const std::int64_t& max_deltas,
                          const std::int64_t& max_bytes, const std::int64_t& wait_ms) override {
        api::ChatPage result;
        std::unique_lock<std::mutex> lock(mu_);
        auto op = find_locked(request);
        if (!op) {
            result.outcome = api::PageOutcome::Unknown;
            result.next = cursor < 0 ? 0 : cursor;
            return result;
        }
        if (cursor < 0 || cursor > static_cast<std::int64_t>(op->events.size())) {
            result.outcome = api::PageOutcome::Invalid;
            return result;
        }
        op->observed = Clock::now();
        if (wait_ms > 0 && !op->ended && cursor == static_cast<std::int64_t>(op->events.size())) {
            auto until = Clock::now() + std::chrono::milliseconds(wait_ms);
            const auto call = api::call_context();
            if (call.deadline && *call.deadline < until) until = *call.deadline;
            ++op->observers;
            changed_.wait_until(lock, until, [&] { return op->ended || cursor < static_cast<std::int64_t>(op->events.size()); });
            --op->observers;
            op->observed = Clock::now();
        }
        result.outcome = api::PageOutcome::Page;
        result.events = page(op->events, cursor, max_deltas, max_bytes);
        result.next = cursor + static_cast<std::int64_t>(result.events.size());
        result.at_end = op->ended && result.next >= static_cast<std::int64_t>(op->events.size());
        return result;
    }

    api::ChatCancellation cancel(const std::string& request) override {
        api::ChatCancellation result;
        std::lock_guard<std::mutex> lock(mu_);
        auto op = find_locked(request);
        if (!op) {
            result.outcome = api::CancelOutcome::Unknown;
            return result;
        }
        if (op->ended) {
            result.outcome = api::CancelOutcome::Ended;
            result.result_outcome = op->outcome;
            return result;
        }
        op->cancel = true;
        result.outcome = api::CancelOutcome::Cancelled;
        result.result_outcome = api::ChatResultOutcome::Cancelled;
        return result;
    }

    // --- preload@1 -------------------------------------------------------

    api::PreloadReply preload(const api::Request& request) override {
        api::PreloadReply reply;
        auto answer = [&](api::PreloadOutcome outcome, std::string reason, std::int64_t tokens = 0) {
            reply.outcome = outcome;
            reply.reason = std::move(reason);
            const bool routed = outcome == api::PreloadOutcome::Evaluated || outcome == api::PreloadOutcome::Loaded || outcome == api::PreloadOutcome::Busy;
            reply.host = routed ? kProgram : "";
            reply.model = routed ? request.model : "";
            reply.tokens = tokens;
            return reply;
        };
        if (request.messages.empty() || request.messages.back().role == api::Role::User) return answer(api::PreloadOutcome::Invalid, "messages");
        if (!wait_loaded()) return answer(api::PreloadOutcome::Unavailable, "caller");
        if (!ctx_) return answer(api::PreloadOutcome::UnsupportedFeature, "preload");
        {
            std::lock_guard<std::mutex> lock(mu_);
            if (used_) return answer(api::PreloadOutcome::Busy, "engine:used");
            if (preloading_) return answer(api::PreloadOutcome::Busy, "preload:running");
            preloading_ = true;
        }
        struct Done {
            Engine* e;
            ~Done() {
                std::lock_guard<std::mutex> lock(e->mu_);
                e->preloading_ = false;
            }
        } done{this};

        std::vector<common_chat_msg> messages;
        std::string unsupported;
        for (const auto& m : request.messages)
            if (!add_message(messages, m.role, m.parts, unsupported)) return answer(api::PreloadOutcome::Refused, unsupported);
        std::string prompt;
        try {
            common_chat_templates_inputs in;
            in.messages = std::move(messages);
            in.add_generation_prompt = false;
            prompt = common_chat_templates_apply(templates_.get(), in).prompt;
        } catch (const std::exception& e) {
            return answer(api::PreloadOutcome::Refused, std::string("template:") + e.what());
        }
        const auto tokens = common_tokenize(vocab_, prompt, true, true);
        if (tokens.empty()) return answer(api::PreloadOutcome::Loaded, "prefix:short");
        if (tokens.size() >= static_cast<std::size_t>(llama_n_ctx(ctx_))) return answer(api::PreloadOutcome::Refused, "prefix:too_long");

        std::unique_lock<std::timed_mutex> compute(compute_, std::defer_lock);
        const auto call = api::call_context();
        if (call.deadline ? !compute.try_lock_until(*call.deadline) : (compute.lock(), false))
            return answer(api::PreloadOutcome::Unavailable, "caller");
        bool taken = false;
        std::size_t reused = 0;
        const Eval e = evaluate(tokens, false, reused, [&] {
            std::lock_guard<std::mutex> lock(mu_);
            taken = !queue_.empty();
            return taken || api::call_context().done();
        });
        if (e == Eval::Failed) return answer(api::PreloadOutcome::Unavailable, "engine:decode");
        if (e == Eval::Stopped) return taken ? answer(api::PreloadOutcome::Busy, "engine:used") : answer(api::PreloadOutcome::Unavailable, "caller");
        return answer(api::PreloadOutcome::Evaluated, "", static_cast<std::int64_t>(tokens.size()));
    }

    // --- embed@1 ---------------------------------------------------------

    api::Embeddings embed(const api::EmbedRequest& request) override {
        api::Embeddings reply;
        auto answer = [&](api::EmbedOutcome outcome, std::string reason) {
            reply = {};
            reply.outcome = outcome;
            reply.reason = std::move(reason);
            return reply;
        };
        if (request.inputs.empty() || request.inputs.size() > kMaxEmbedInputs) return answer(api::EmbedOutcome::Invalid, "inputs");
        for (const auto& input : request.inputs)
            if (input.empty() || input.size() > kMaxEmbedInputBytes) return answer(api::EmbedOutcome::Invalid, "inputs");
        if (request.dimensions < 0 || request.dimensions > 4096) return answer(api::EmbedOutcome::Invalid, "dimensions");
        if (!wait_loaded()) return answer(api::EmbedOutcome::Unavailable, "caller");
        const auto n_embd = static_cast<std::int64_t>(llama_model_n_embd(model_));
        if (request.dimensions != 0 && request.dimensions != n_embd) return answer(api::EmbedOutcome::Unavailable, "upstream:dimensions");
        if (n_embd * static_cast<std::int64_t>(request.inputs.size()) > static_cast<std::int64_t>(kMaxEmbedValues))
            return answer(api::EmbedOutcome::Unavailable, "upstream:too_large");

        std::unique_lock<std::timed_mutex> compute(compute_, std::defer_lock);
        const auto call = api::call_context();
        if (call.deadline ? !compute.try_lock_until(*call.deadline) : (compute.lock(), false))
            return answer(api::EmbedOutcome::Unavailable, "caller");
        std::vector<std::vector<llama_token>> inputs;
        std::size_t longest = 0;
        for (const auto& input : request.inputs) {
            inputs.push_back(common_tokenize(vocab_, input, true, false));
            longest = std::max(longest, inputs.back().size());
        }
        const int train = llama_model_n_ctx_train(model_);
        const auto limit = static_cast<std::size_t>(train > 0 ? std::min(options_.embed_size, train) : options_.embed_size);
        if (longest == 0 || longest > limit) return answer(api::EmbedOutcome::Invalid, "inputs:tokens");
        if (!embed_ctx_ || llama_n_ctx(embed_ctx_) < longest) {
            const auto made = Clock::now();
            if (!make_embed_context(std::min(limit, (longest + 511) / 512 * 512))) return answer(api::EmbedOutcome::Unavailable, "engine:context");
            log_line("embedding context of " + std::to_string(llama_n_ctx(embed_ctx_)) + " tokens made in " +
                     std::to_string(std::chrono::duration_cast<std::chrono::milliseconds>(Clock::now() - made).count()) + " ms");
        }

        const bool encode = llama_model_has_encoder(model_) && !llama_model_has_decoder(model_);
        std::int64_t counted = 0;
        std::vector<std::string> vectors;
        for (const auto& tokens : inputs) {
            if (api::call_context().done()) return answer(api::EmbedOutcome::Unavailable, "caller");
            if (auto memory = llama_get_memory(embed_ctx_)) llama_memory_clear(memory, true);
            llama_batch batch = llama_batch_init(static_cast<std::int32_t>(tokens.size()), 0, 1);
            for (std::size_t i = 0; i < tokens.size(); ++i) {
                batch.token[i] = tokens[i];
                batch.pos[i] = static_cast<llama_pos>(i);
                batch.n_seq_id[i] = 1;
                batch.seq_id[i][0] = 0;
                batch.logits[i] = true;
            }
            batch.n_tokens = static_cast<std::int32_t>(tokens.size());
            const int rc = encode ? llama_encode(embed_ctx_, batch) : llama_decode(embed_ctx_, batch);
            llama_batch_free(batch);
            const float* values = rc == 0 ? llama_get_embeddings_seq(embed_ctx_, 0) : nullptr;
            if (!values) return answer(api::EmbedOutcome::Unavailable, "engine:decode");
            double norm = 0;
            for (std::int64_t i = 0; i < n_embd; ++i) norm += double(values[i]) * values[i];
            norm = norm > 0 ? 1.0 / std::sqrt(norm) : 0.0;
            std::vector<std::uint8_t> bytes(static_cast<std::size_t>(n_embd) * 4);
            for (std::int64_t i = 0; i < n_embd; ++i) {
                const float v = static_cast<float>(values[i] * norm);
                std::uint32_t u;
                std::memcpy(&u, &v, 4);
                for (int b = 0; b < 4; ++b) bytes[static_cast<std::size_t>(i) * 4 + b] = static_cast<std::uint8_t>(u >> (8 * b));
            }
            vectors.push_back(base64(bytes.data(), bytes.size()));
            counted += static_cast<std::int64_t>(tokens.size());
        }
        reply = {};
        reply.outcome = api::EmbedOutcome::Completed;
        reply.vectors = std::move(vectors);
        reply.dimensions = n_embd;
        reply.usage.input = counted;
        reply.host = kProgram;
        reply.model = request.model;
        return reply;
    }

private:
    enum class State { Loading, Ready };

    [[noreturn]] static void fail(const std::string& why) {
        log_line(why);
        std::fflush(stderr);
        std::_Exit(4);
    }

    std::shared_ptr<ChatOp> find_locked(const std::string& id) {
        auto it = ops_.find(id);
        return it == ops_.end() ? nullptr : it->second;
    }

    // wait_loaded waits for the model within the caller's deadline.
    bool wait_loaded() {
        std::unique_lock<std::mutex> lock(mu_);
        const auto call = api::call_context();
        auto loaded = [&] { return state_ == State::Ready; };
        if (call.deadline) return changed_.wait_until(lock, *call.deadline, loaded);
        changed_.wait(lock, loaded);
        return true;
    }

    // make_embed_context makes the embedding context for inputs of up to size
    // tokens, each decoded in one batch. It is sized to the longest input
    // seen, in steps of 512 tokens up to --embed-size: the context reserves
    // its graph, logits included, for a whole batch.
    bool make_embed_context(std::size_t size) {
        if (embed_ctx_) llama_free(embed_ctx_);
        llama_context_params cp = llama_context_default_params();
        cp.n_ctx = cp.n_batch = cp.n_ubatch = static_cast<std::uint32_t>(size);
        cp.n_seq_max = 1;
        cp.embeddings = true;
        cp.no_perf = true;
        if (options_.threads > 0) cp.n_threads = cp.n_threads_batch = options_.threads;
        embed_ctx_ = llama_init_from_model(model_, cp);
        if (embed_ctx_ && llama_pooling_type(embed_ctx_) == LLAMA_POOLING_TYPE_NONE) {
            // A model without its own pooling, such as a chat model, answers
            // the mean of its token embeddings.
            llama_free(embed_ctx_);
            cp.pooling_type = LLAMA_POOLING_TYPE_MEAN;
            embed_ctx_ = llama_init_from_model(model_, cp);
        }
        return embed_ctx_ != nullptr;
    }

    // evaluate brings the chat sequence to tokens, reusing the prefix the KV
    // cache already holds. With logits it leaves the last token's logits to
    // sample from. stop is asked between batches.
    template <class Stop>
    Eval evaluate(const std::vector<llama_token>& tokens, bool logits, std::size_t& reused, Stop stop) {
        std::size_t n = 0;
        while (n < cached_.size() && n < tokens.size() && cached_[n] == tokens[n]) ++n;
        if (logits && n == tokens.size() && n > 0) --n;
        llama_memory_t memory = llama_get_memory(ctx_);
        if (!llama_memory_seq_rm(memory, 0, static_cast<llama_pos>(n), -1)) {
            llama_memory_clear(memory, true);
            n = 0;
        }
        cached_.resize(n);
        reused = n;
        const auto batch = static_cast<std::size_t>(options_.batch);
        for (std::size_t at = n; at < tokens.size(); at += batch) {
            if (stop()) return Eval::Stopped;
            const auto count = std::min(batch, tokens.size() - at);
            if (llama_decode(ctx_, llama_batch_get_one(const_cast<llama_token*>(tokens.data() + at), static_cast<std::int32_t>(count))) != 0) {
                llama_memory_clear(memory, true);
                cached_.clear();
                return Eval::Failed;
            }
            cached_.insert(cached_.end(), tokens.begin() + static_cast<std::ptrdiff_t>(at), tokens.begin() + static_cast<std::ptrdiff_t>(at + count));
        }
        return Eval::Done;
    }

    void push(ChatOp& op, api::ChatEvent e) {
        {
            std::lock_guard<std::mutex> lock(mu_);
            e.sequence = static_cast<std::int64_t>(op.events.size());
            op.events.push_back(std::move(e));
        }
        changed_.notify_all();
    }

    void finish(ChatOp& op, api::ChatResult result, const api::ChatUsage& usage, bool text) {
        if (text) {
            api::ChatEvent block;
            block.kind = api::ChatEventKind::BlockEnd;
            block.block_end = api::ChatBlockEnd{};
            push(op, block);
        }
        api::ChatEvent used;
        used.kind = api::ChatEventKind::Usage;
        used.usage = usage;
        push(op, used);
        result.usage = usage;
        api::ChatEvent end;
        end.kind = api::ChatEventKind::End;
        end.end = result;
        {
            std::lock_guard<std::mutex> lock(mu_);
            end.sequence = static_cast<std::int64_t>(op.events.size());
            op.events.push_back(std::move(end));
            op.outcome = result.outcome;
            op.ended = true;
        }
        changed_.notify_all();
    }

    // stopped answers why op must end now: cancelled, unobserved, or not.
    const char* stopped(ChatOp& op) {
        std::lock_guard<std::mutex> lock(mu_);
        if (op.cancel) return "cancelled";
        if (op.observers == 0 && Clock::now() - op.observed > std::chrono::milliseconds(kIdleMs)) return "unobserved";
        return nullptr;
    }

    // work runs the queued chat requests one at a time.
    void work() {
        for (;;) {
            std::shared_ptr<ChatOp> op;
            {
                std::unique_lock<std::mutex> lock(mu_);
                changed_.wait(lock, [&] { return !queue_.empty(); });
                op = queue_.front();
                queue_.pop_front();
            }
            std::lock_guard<std::timed_mutex> compute(compute_);
            try {
                generate(*op);
            } catch (const std::exception& e) {
                api::ChatResult r;
                r.outcome = api::ChatResultOutcome::Failed;
                r.cause = std::string("engine:") + e.what();
                bool ended;
                {
                    std::lock_guard<std::mutex> lock(mu_);
                    ended = op->ended;
                }
                if (!ended) finish(*op, r, api::ChatUsage{}, false);
            }
        }
    }

    void generate(ChatOp& op) {
        api::ChatUsage usage;
        auto failed = [&](std::string cause, api::ChatResultOutcome outcome = api::ChatResultOutcome::Failed) {
            api::ChatResult r;
            r.outcome = outcome;
            r.cause = std::move(cause);
            finish(op, r, usage, false);
        };
        if (const char* why = stopped(op)) return failed(why, api::ChatResultOutcome::Cancelled);

        const auto& content = op.request.content;
        std::vector<common_chat_msg> messages;
        std::string unsupported;
        for (const auto& m : content.messages)
            if (!add_message(messages, m.role, m.parts, unsupported)) return failed(unsupported);
        common_chat_templates_inputs in;
        in.messages = std::move(messages);
        in.add_generation_prompt = true;
        if (content.options && content.options->reasoning && content.options->reasoning->effort == api::ChatReasoningEffort::None)
            in.enable_thinking = false;
        common_chat_params rendered;
        try {
            rendered = common_chat_templates_apply(templates_.get(), in);
        } catch (const std::exception& e) {
            return failed(std::string("template:") + e.what());
        }
        const auto prompt = common_tokenize(vocab_, rendered.prompt, true, true);
        const auto n_ctx = static_cast<std::size_t>(llama_n_ctx(ctx_));
        usage.input = static_cast<std::int64_t>(prompt.size());
        if (prompt.empty()) return failed("prompt:empty");
        if (prompt.size() >= n_ctx) return failed("prompt:too_long");

        std::size_t reused = 0;
        const char* why = nullptr;
        const Eval e = evaluate(prompt, true, reused, [&] { return (why = stopped(op)) != nullptr; });
        if (e == Eval::Stopped) return failed(why, api::ChatResultOutcome::Cancelled);
        if (e == Eval::Failed) return failed("engine:decode");
        usage.cache_read = static_cast<std::int64_t>(reused);

        // Sampling: the caller's temperature, the engine's default 0.8
        // otherwise; zero is greedy.
        const auto& options = content.options;
        const double temperature = options && options->temperature ? double(options->temperature->milli) / 1000.0 : 0.8;
        std::unique_ptr<llama_sampler, decltype(&llama_sampler_free)> sampler(llama_sampler_chain_init(llama_sampler_chain_default_params()), &llama_sampler_free);
        if (temperature <= 0) {
            llama_sampler_chain_add(sampler.get(), llama_sampler_init_greedy());
        } else {
            llama_sampler_chain_add(sampler.get(), llama_sampler_init_top_k(40));
            llama_sampler_chain_add(sampler.get(), llama_sampler_init_top_p(0.95f, 1));
            llama_sampler_chain_add(sampler.get(), llama_sampler_init_min_p(0.05f, 1));
            llama_sampler_chain_add(sampler.get(), llama_sampler_init_temp(static_cast<float>(temperature)));
            llama_sampler_chain_add(sampler.get(), llama_sampler_init_dist(std::random_device{}()));
        }
        std::vector<std::string> caller_stops = options ? options->stop : std::vector<std::string>{};
        std::vector<std::string> stops = caller_stops;
        stops.insert(stops.end(), rendered.additional_stops.begin(), rendered.additional_stops.end());
        const std::int64_t limit = options && options->max_output > 0 ? options->max_output : static_cast<std::int64_t>(n_ctx);

        std::string pending;
        bool text = false;
        auto emit = [&](const std::string& bytes) {
            if (bytes.empty()) return;
            api::ChatEvent ev;
            ev.kind = api::ChatEventKind::Part;
            api::ChatPart part;
            part.kind = api::ChatPartKind::Text;
            part.text = valid_utf8(bytes);
            ev.part = part;
            push(op, ev);
            text = true;
        };
        api::ChatResult result;
        result.outcome = api::ChatResultOutcome::Completed;
        std::int64_t output = 0;
        for (;;) {
            if ((why = stopped(op)) != nullptr) {
                emit(pending.substr(0, utf8_boundary(pending, pending.size())));
                usage.output = output;
                result.outcome = api::ChatResultOutcome::Cancelled;
                result.cause = why;
                return finish(op, result, usage, text);
            }
            if (output >= limit || cached_.size() >= n_ctx) {
                result.finish_reason = "length";
                break;
            }
            llama_token token = llama_sampler_sample(sampler.get(), ctx_, -1);
            if (llama_vocab_is_eog(vocab_, token)) {
                result.finish_reason = "stop";
                break;
            }
            ++output;
            pending += common_token_to_piece(vocab_, token, false);
            std::size_t found = std::string::npos, which = 0;
            for (std::size_t i = 0; i < stops.size(); ++i) {
                if (stops[i].empty()) continue;
                const auto at = pending.find(stops[i]);
                if (at < found) found = at, which = i;
            }
            if (found != std::string::npos) {
                pending.resize(found);
                result.finish_reason = "stop";
                if (which < caller_stops.size()) result.stop_sequence = caller_stops[which];
                break;
            }
            std::size_t hold = 0;
            for (const auto& s : stops)
                for (std::size_t len = std::min(s.size() ? s.size() - 1 : 0, pending.size()); len > hold; --len)
                    if (pending.compare(pending.size() - len, len, s, 0, len) == 0) {
                        hold = len;
                        break;
                    }
            const auto n = utf8_boundary(pending, pending.size() - hold);
            emit(pending.substr(0, n));
            pending.erase(0, n);
            if (llama_decode(ctx_, llama_batch_get_one(&token, 1)) != 0) {
                llama_memory_clear(llama_get_memory(ctx_), true);
                cached_.clear();
                usage.output = output;
                result.outcome = api::ChatResultOutcome::Failed;
                result.cause = "engine:decode";
                return finish(op, result, usage, text);
            }
            cached_.push_back(token);
        }
        emit(pending);
        usage.output = output;
        finish(op, result, usage, text);
    }

    Options options_;
    const std::string epoch_ = history_epoch();

    std::mutex mu_;
    std::condition_variable changed_;
    State state_ = State::Loading;
    bool used_ = false, preloading_ = false;
    std::map<std::string, std::shared_ptr<ChatOp>> ops_;
    std::map<std::string, std::string> by_key_;
    std::deque<std::string> order_;
    std::deque<std::shared_ptr<ChatOp>> queue_;
    std::uint64_t next_ = 0;

    // compute_ serializes every use of the model's contexts.
    std::timed_mutex compute_;
    llama_model* model_ = nullptr;
    const llama_vocab* vocab_ = nullptr;
    llama_context* ctx_ = nullptr;
    llama_context* embed_ctx_ = nullptr;
    common_chat_templates_ptr templates_;
    std::vector<llama_token> cached_;
};

bool number(const char* text, int& out) {
    char* end = nullptr;
    const long v = std::strtol(text, &end, 10);
    if (!end || *end || v < -1 || v > (1 << 24)) return false;
    out = static_cast<int>(v);
    return true;
}

bool parse(int argc, char** argv, Options& o) {
    for (int i = 1; i < argc; ++i) {
        const std::string a = argv[i];
        if (a == "--verbose") {
            o.verbose = true;
            continue;
        }
        if (i + 1 >= argc) return false;
        const char* v = argv[++i];
        if (a == "--endpoint") o.endpoint = v;
        else if (a == "--model") o.model = v;
        else if (a == "--ctx-size") { if (!number(v, o.ctx_size) || o.ctx_size < 256) return false; }
        else if (a == "--n-gpu-layers") { if (!number(v, o.gpu_layers)) return false; }
        else if (a == "--threads") { if (!number(v, o.threads) || o.threads < 0) return false; }
        else if (a == "--batch-size") { if (!number(v, o.batch) || o.batch < 32) return false; }
        else if (a == "--ubatch-size") { if (!number(v, o.ubatch) || o.ubatch < 32) return false; }
        else if (a == "--embed-size") { if (!number(v, o.embed_size) || o.embed_size < 64) return false; }
        else return false;
    }
    return !o.endpoint.empty() && !o.model.empty();
}

void llama_log(ggml_log_level level, const char* text, void* verbose) {
    if (*static_cast<bool*>(verbose) || level == GGML_LOG_LEVEL_WARN || level == GGML_LOG_LEVEL_ERROR) std::fputs(text, stderr);
}

// load_backends loads the ggml backend libraries beside this program only.
void load_backends() {
#ifdef _WIN32
    std::wstring path(32768, L'\0');
    const DWORD n = ::GetModuleFileNameW(nullptr, path.data(), static_cast<DWORD>(path.size()));
    path.resize(n);
    path = path.substr(0, path.find_last_of(L"\\/"));
    const int bytes = ::WideCharToMultiByte(CP_UTF8, 0, path.c_str(), -1, nullptr, 0, nullptr, nullptr);
    std::string dir(static_cast<std::size_t>(bytes > 0 ? bytes : 1), '\0');
    ::WideCharToMultiByte(CP_UTF8, 0, path.c_str(), -1, dir.data(), bytes, nullptr, nullptr);
    dir.resize(std::strlen(dir.c_str()));
    ggml_backend_load_all_from_path(dir.c_str());
#else
    ggml_backend_load_all();
#endif
}
}  // namespace

int main(int argc, char** argv) {
    // Every line this engine and llama.cpp's common library print goes to
    // standard error; standard output stays silent.
#ifdef _WIN32
    _dup2(_fileno(stderr), _fileno(stdout));
#else
    dup2(2, 1);
#endif
    Options options;
    if (!parse(argc, argv, options)) {
        std::fprintf(stderr, "usage: %s --endpoint oa-endpoint:<N> --model oa-loan:<N>|PATH [--ctx-size N] [--n-gpu-layers N] "
                             "[--threads N] [--batch-size N] [--ubatch-size N] [--embed-size N] [--verbose]\n", kProgram);
        return 2;
    }
    llama_log_set(llama_log, &options.verbose);
    int code = 0;
    try {
        abstraction::ipc::ReceiverOptions receiver_options;
        receiver_options.log = log_line;
        receiver_options.capabilities = abstraction::ipc::kCapabilityTimeout;
        abstraction::ipc::Receiver receiver(options.endpoint, receiver_options);
        load_backends();
        llama_backend_init();
        // The engine lives until the process ends; its worker never stops.
        auto& engine = *new Engine(options);
        api::ChatV3Dispatcher chat(engine);
        api::EmbedderDispatcher embed(engine);
        api::PreloaderDispatcher preload(engine);
        std::thread([&engine] { engine.load(); }).detach();
        abstraction::ipc::ReceiverHandlers handlers;
        handlers.watched = [&](std::string_view frame, const std::atomic<bool>& closed) -> std::string {
            const std::string service = api::detail::service_payload(frame).service;
            if (service == api::EmbedderService::kWireName) return embed.exchange_frame(frame, &closed);
            if (service == api::PreloaderService::kWireName) return preload.exchange_frame(frame, &closed);
            if (service == api::kEndpointContract || service == api::kEndpointV2Contract)
                return api::describe_endpoint(frame, kProgram, kVersion, chat, embed, preload);
            return chat.exchange_frame(frame, &closed);
        };
        receiver.serve(handlers);
    } catch (const std::exception& e) {
        std::fprintf(stderr, "%s: %s\n", kProgram, e.what());
        code = 3;
    }
    // The worker and the receiver's threads may still run: end without
    // destroying the model under them.
    std::fflush(stderr);
    std::_Exit(code);
}

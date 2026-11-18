// llama-chat-engine: OA's llama.cpp engine on chat-engine@1 (architect ruling
// 2026-12-12, engine interface, S2; adopters/llamacpp/README.md).
//
// It serves the engine base and abstraction.inference/chat-engine@1 on the
// channel its launcher hands it in ABSTRACTION_ENGINE, through OA's engine
// SDK. load takes a model OA lent: its weights part is a read-only view the
// SDK mapped, and llama.cpp reads it as oa-view:<model>. generate renders
// the conversation with the model's chat template, reuses the prefix the
// previous turn left in the KV cache, and streams the answer's text and
// reasoning as it is sampled; tool calls come back in Generated. It opens
// no port and writes no file; it logs to standard error.
#define OA_MODEL_BYTES_IMPLEMENTATION
#include <abstraction/provider/engine/base/rec.h>
#include <abstraction/inference/engine/rec.h>

#include "chat.h"
#include "common.h"
#include "ggml-backend.h"
#include "llama.h"
#include "llama_chat.h"
#include "prompt_tokens.h"

#include <chrono>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <map>
#include <mutex>
#include <string>
#include <vector>

#ifdef _WIN32
#include <io.h>
#else
#include <unistd.h>
#endif

namespace base = abstraction::provider::engine::base;
namespace chat = abstraction::inference::engine;
namespace oa = abstraction::engine;
using Clock = std::chrono::steady_clock;

namespace {

constexpr const char* kProgram = "llama-chat-engine";

struct Options {
    int ctx_size = 8192, gpu_layers = -1, threads = 0, batch = 2048, ubatch = 512;
    bool verbose = false;
};

void log_line(const std::string& line) { std::fprintf(stderr, "%s: %s\n", kProgram, line.c_str()); }

std::int64_t since(Clock::time_point t) {
    return std::chrono::duration_cast<std::chrono::milliseconds>(Clock::now() - t).count();
}

const char* role_word(chat::Role role) {
    switch (role) {
        case chat::Role::System: return "system";
        case chat::Role::User: return "user";
        case chat::Role::Assistant: return "assistant";
        case chat::Role::Tool: return "tool";
    }
    return "user";
}

std::string read_bytes(std::istream& in, std::int32_t n) {
    std::string s(static_cast<std::size_t>(n > 0 ? n : 0), '\0');
    if (n > 0 && !in.read(&s[0], n)) throw std::runtime_error("the texts stream ended early");
    return s;
}

// Loaded is one model and its chat context.
struct Loaded {
    oa::Model lent;
    llama_model* model = nullptr;
    llama_context* ctx = nullptr;
    common_chat_templates_ptr templates;
    oa_engine::Sequence seq;
};

class Engine : public base::Base, public chat::ChatEngine {
public:
    explicit Engine(Options options) : options_(options) {}

    base::Loaded load(const base::Load& request, const oa::Model& model, const oa::Cancellation&) override {
        const auto started = Clock::now();
        const oa::View weights = model.part("weights");
        if (weights.size == 0) throw std::runtime_error("the model lends no weights part");
        std::lock_guard<std::mutex> lock(mu_);
        if (!models_.empty()) throw oa::Unsupported("this engine holds one model at a time");
        auto m = std::make_unique<Loaded>();
        m->lent = model;
        llama_oa_view_set(request.model.c_str(), weights.data, weights.size);
        llama_model_params mp = llama_model_default_params();
        mp.n_gpu_layers = options_.gpu_layers;
        m->model = llama_model_load_from_file(("oa-view:" + request.model).c_str(), mp);
        if (!m->model) throw std::runtime_error("the model did not load");
        if (!llama_model_has_decoder(m->model)) {
            llama_model_free(m->model);
            throw oa::Unsupported("the model has no decoder");
        }
        llama_context_params cp = llama_context_default_params();
        cp.n_ctx = static_cast<std::uint32_t>(options_.ctx_size);
        cp.n_batch = static_cast<std::uint32_t>(options_.batch);
        cp.n_ubatch = static_cast<std::uint32_t>(std::min(options_.ubatch, options_.batch));
        cp.n_seq_max = 1;
        cp.no_perf = true;
        if (options_.threads > 0) cp.n_threads = cp.n_threads_batch = options_.threads;
        m->ctx = llama_init_from_model(m->model, cp);
        if (!m->ctx) {
            llama_model_free(m->model);
            throw std::runtime_error("the chat context was not made");
        }
        try {
            m->templates = common_chat_templates_init(m->model, "");
        } catch (const std::exception& e) {
            log_line(std::string("the model's chat template does not parse (") + e.what() + "); using chatml");
            m->templates = common_chat_templates_init(m->model, "chatml");
        }
        m->seq.ctx = m->ctx;
        m->seq.batch = static_cast<std::size_t>(options_.batch);
        models_[request.model] = std::move(m);
        base::Loaded out;
        out.load_ms = since(started);
        log_line("loaded " + request.model + " in " + std::to_string(out.load_ms) + " ms");
        return out;
    }

    void unload(const std::string& model, const oa::Cancellation&) override {
        std::lock_guard<std::mutex> lock(mu_);
        auto it = models_.find(model);
        if (it == models_.end()) return;
        llama_free(it->second->ctx);
        llama_model_free(it->second->model);
        models_.erase(it);
    }

    base::AdapterLoaded load_adapter(const base::LoadAdapter&, const oa::Model&, const oa::Cancellation&) override {
        throw oa::Unsupported("adapters");
    }
    void unload_adapter(const std::string&, const std::string&, const oa::Cancellation&) override { throw oa::Unsupported("adapters"); }

    base::MemoryUse memory(const oa::Cancellation&) override { return {}; }

    // kInlineArguments is the most a ToolCall record carries inline.
    static constexpr std::size_t kInlineArguments = 32 * 1024;

    chat::Generated generate(const chat::Generate& request, oa::Records<chat::Message>& messages, std::istream& texts,
                             const std::vector<oa::View>& media, std::ostream& text, std::ostream& reasoning, std::ostream& arguments, oa::Records<chat::ToolCall>& calls, oa::RecordWriter<chat::ToolCall>& tool_calls,
                             const std::function<void(const chat::TokenIds&)>&, const oa::Cancellation& cancellation) override {
        if (request.grammar || !request.adapters.empty() || request.draft) throw oa::Unsupported("grammar, adapters and draft");
        if (!media.empty()) throw oa::Unsupported("media");
        std::lock_guard<std::mutex> lock(mu_);
        auto it = models_.find(request.model);
        if (it == models_.end()) throw std::runtime_error("the model is not loaded");
        Loaded& m = *it->second;
        const llama_vocab* vocab = llama_model_get_vocab(m.model);

        common_chat_templates_inputs in;
        for (const auto& tool : request.tools) {
            common_chat_tool t;
            t.name = tool.name;
            t.description = read_bytes(texts, tool.description_bytes);
            t.parameters = read_bytes(texts, tool.parameters_bytes);
            in.tools.push_back(std::move(t));
        }
        chat::Message msg;
        while (messages.next(msg)) {
            common_chat_msg c;
            c.role = role_word(msg.role);
            c.content = read_bytes(texts, msg.text_bytes);
            c.reasoning_content = read_bytes(texts, msg.reasoning_bytes);
            c.tool_call_id = msg.tool_call_id;
            // A host from before the calls stream lists the calls in the
            // message; a newer one sends call_count records on calls, and
            // arguments past 32 KiB follow the message's reasoning on texts.
            for (const auto& call : msg.tool_calls) c.tool_calls.push_back({call.name, call.arguments, call.id});
            for (std::int32_t i = 0; i < msg.call_count.value_or(0); ++i) {
                chat::ToolCall call;
                if (!calls.next(call)) throw std::runtime_error("the calls stream ended before a message's calls");
                if (call.arguments_bytes) call.arguments = read_bytes(texts, *call.arguments_bytes);
                c.tool_calls.push_back({call.name, call.arguments, call.id});
            }
            if (!msg.media.empty()) throw oa::Unsupported("media");
            in.messages.push_back(std::move(c));
        }
        in.add_generation_prompt = true;
        common_chat_session session(m.templates.get(), vocab, in);
        const auto prompt = oa_engine::prompt_tokens(vocab, session.prompt());
        const auto n_ctx = static_cast<std::size_t>(llama_n_ctx(m.ctx));
        if (prompt.empty()) throw std::runtime_error("the prompt is empty");
        if (prompt.size() >= n_ctx) throw std::runtime_error("the prompt does not fit the context");

        chat::Generated out;
        out.usage.prompt_tokens = static_cast<std::int64_t>(prompt.size());
        const auto started = Clock::now();
        std::size_t reused = 0;
        const auto e = m.seq.evaluate(prompt, true, reused, [&] { return cancellation.cancelled(); });
        if (e == oa_engine::Eval::Stopped) throw std::runtime_error("cancelled");
        if (e == oa_engine::Eval::Failed) throw std::runtime_error("the prompt did not decode");
        out.prefill_ms = since(started);
        out.cached_tokens = static_cast<std::int64_t>(reused);

        const auto& s = request.sampling;
        const double temperature = s && s->temperature_milli ? double(*s->temperature_milli) / 1000.0 : 0.8;
        auto sampler = oa_engine::sampler(temperature, s && s->seed ? &*s->seed : nullptr);
        std::vector<std::string> stops = request.stop;
        const auto& extra = session.additional_stops();
        stops.insert(stops.end(), extra.begin(), extra.end());
        const std::int64_t limit = request.max_tokens > 0 ? request.max_tokens : static_cast<std::int64_t>(n_ctx);

        // The session parses the released text into content, reasoning and
        // tool calls; each new tail of content and reasoning is streamed.
        std::size_t sent_text = 0, sent_reasoning = 0;
        auto stream = [&](const common_chat_msg& parsed) {
            if (parsed.content.size() > sent_text) {
                text << oa_engine::valid_utf8(parsed.content.substr(sent_text)) << std::flush;
                sent_text = parsed.content.size();
            }
            if (parsed.reasoning_content.size() > sent_reasoning) {
                reasoning << oa_engine::valid_utf8(parsed.reasoning_content.substr(sent_reasoning)) << std::flush;
                sent_reasoning = parsed.reasoning_content.size();
            }
        };
        auto release = [&](const std::string& bytes) {
            if (!bytes.empty()) stream(session.feed(common_chat_input(bytes)));
        };
        std::string pending;
        out.finish = chat::Finish::Length;
        std::int64_t output = 0;
        for (;;) {
            if (cancellation.cancelled()) throw std::runtime_error("cancelled");
            if (output >= limit || m.seq.cached.size() >= n_ctx) break;
            const llama_token token = llama_sampler_sample(sampler.get(), m.ctx, -1);
            if (llama_vocab_is_eog(vocab, token)) {
                out.finish = chat::Finish::Stop;
                break;
            }
            ++output;
            pending += common_token_to_piece(vocab, token, false);
            std::size_t found = std::string::npos;
            for (const auto& stop : stops) {
                if (stop.empty()) continue;
                found = std::min(found, pending.find(stop));
            }
            if (found != std::string::npos) {
                pending.resize(found);
                out.finish = chat::Finish::Stop;
                break;
            }
            const auto n = oa_engine::utf8_boundary(pending, pending.size() - oa_engine::held(pending, stops));
            release(pending.substr(0, n));
            pending.erase(0, n);
            if (!m.seq.accept(token)) throw std::runtime_error("a token did not decode");
        }
        release(pending);
        const common_chat_msg& parsed = session.finish();
        stream(parsed);
        // Each call leaves as one record of tool_calls; arguments past 32 KiB
        // follow on the arguments stream.
        int n = 0;
        for (const auto& call : parsed.tool_calls) {
            chat::ToolCall c;
            c.id = call.id.empty() ? "call_" + std::to_string(n) : call.id;
            c.name = call.name;
            if (call.arguments.size() <= kInlineArguments) {
                c.arguments = call.arguments;
            } else {
                c.arguments_bytes = static_cast<std::int32_t>(call.arguments.size());
                arguments << call.arguments << std::flush;
            }
            if (!tool_calls.write(c)) throw std::runtime_error("cancelled");
            ++n;
        }
        if (n > 0) out.finish = chat::Finish::ToolCalls;
        out.usage.completion_tokens = output;
        return out;
    }

    void save_cache(const chat::CacheKey&, std::ostream&, const oa::Cancellation&) override { throw oa::Unsupported("cache"); }
    void restore_cache(const chat::CacheKey&, oa::View, const oa::Cancellation&) override { throw oa::Unsupported("cache"); }

private:
    Options options_;
    // mu_ serializes every use of the models and their contexts.
    std::mutex mu_;
    std::map<std::string, std::unique_ptr<Loaded>> models_;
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
        if (a == "--ctx-size") { if (!number(v, o.ctx_size) || o.ctx_size < 256) return false; }
        else if (a == "--n-gpu-layers") { if (!number(v, o.gpu_layers)) return false; }
        else if (a == "--threads") { if (!number(v, o.threads) || o.threads < 0) return false; }
        else if (a == "--batch-size") { if (!number(v, o.batch) || o.batch < 32) return false; }
        else if (a == "--ubatch-size") { if (!number(v, o.ubatch) || o.ubatch < 32) return false; }
        else return false;
    }
    return true;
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
        std::fprintf(stderr, "usage: %s [--ctx-size N] [--n-gpu-layers N] [--threads N] [--batch-size N] [--ubatch-size N] [--verbose]\n", kProgram);
        return 2;
    }
    llama_log_set(llama_log, &options.verbose);
    load_backends();
    llama_backend_init();
    Engine engine(options);
    const int code = base::serve(engine);
    // Models and their contexts may still be held: end without freeing them.
    std::fflush(stderr);
    std::_Exit(code);
}

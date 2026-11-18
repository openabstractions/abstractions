// The engine template's stand-in engine. It serves
// abstraction.inference/chat@3 and speech@1 over OA IPC on
// the endpoint its launcher passes as --endpoint oa-endpoint:<N>, through
// the generated dispatchers and abstraction/ipc/receiver.hpp. It opens no
// port.
//
// Its model is a line of text. A model people download arrives as a
// .safetensors file whose header metadata holds the line under "text";
// OpenAbstractions passes the file's path as --model PATH, from
// {part:weights} in oa-engine.json. Without --model the engine reads
// engine-template-words.txt beside its program, a file of its build.
// OpenAbstractions passes the setting "mood" as --mood plain or --mood loud,
// from {option:mood}. The engine reads its model once at start and exits
// with a message on stderr when the file or the mood is wrong.
//
// chat@3 answers its history window with a fresh epoch per process. Each
// request runs on a worker thread that produces the model file's first line
// one word at a time, one word every 100 ms, then usage and a completed end;
// cancel stops the worker and the request ends cancelled. speech@1 answers with a sine tone as WAV or
// raw 16-bit PCM in chunks of 32 KiB, then a completed end whose delivery
// names the concatenated audio by SHA-256, size and media type.
//
// A real engine replaces load_model, answer and SpeechEngine with its own
// model calls and keeps the rest as it is.
#include <abstraction/ipc/receiver.hpp>
#include <abstraction/inference/api/rec.h>

#include <cctype>
#include <chrono>
#include <cmath>
#include <condition_variable>
#include <cstdint>
#include <cstdio>
#include <cstring>
#include <deque>
#include <fstream>
#include <map>
#include <memory>
#include <mutex>
#include <random>
#include <string>
#include <thread>
#include <vector>

namespace api = abstraction::inference::api;

namespace {
constexpr const char* kProgram = "engine-template";
// build.bat builds in the version oa-engine.json gives.
#ifndef ENGINE_VERSION
#error "build with /DENGINE_VERSION=\"X.Y.Z\", the version in oa-engine.json"
#endif
constexpr const char* kVersion = ENGINE_VERSION;
constexpr std::int64_t kRetentionMs = 60000, kIdleMs = 30000, kRetained = 256;
constexpr std::size_t kKeptOperations = 64, kChunkBytes = 32768;

// SHA-256 (FIPS 180-4), for the speech delivery's digest.
std::string sha256_hex(const std::vector<std::uint8_t>& data) {
    static const std::uint32_t k[64] = {
        0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5, 0xd807aa98, 0x12835b01,
        0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174, 0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc,
        0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da, 0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147,
        0x06ca6351, 0x14292967, 0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
        0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070, 0x19a4c116, 0x1e376c08,
        0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3, 0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208,
        0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2};
    std::uint32_t h[8] = {0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19};
    std::vector<std::uint8_t> m(data);
    const std::uint64_t bits = static_cast<std::uint64_t>(data.size()) * 8;
    m.push_back(0x80);
    while (m.size() % 64 != 56) m.push_back(0);
    for (int i = 7; i >= 0; --i) m.push_back(static_cast<std::uint8_t>(bits >> (i * 8)));
    auto rotr = [](std::uint32_t x, int n) { return (x >> n) | (x << (32 - n)); };
    for (std::size_t at = 0; at < m.size(); at += 64) {
        std::uint32_t w[64];
        for (int i = 0; i < 16; ++i)
            w[i] = (std::uint32_t(m[at + 4 * i]) << 24) | (std::uint32_t(m[at + 4 * i + 1]) << 16) |
                   (std::uint32_t(m[at + 4 * i + 2]) << 8) | m[at + 4 * i + 3];
        for (int i = 16; i < 64; ++i) {
            const std::uint32_t s0 = rotr(w[i - 15], 7) ^ rotr(w[i - 15], 18) ^ (w[i - 15] >> 3);
            const std::uint32_t s1 = rotr(w[i - 2], 17) ^ rotr(w[i - 2], 19) ^ (w[i - 2] >> 10);
            w[i] = w[i - 16] + s0 + w[i - 7] + s1;
        }
        std::uint32_t a = h[0], b = h[1], c = h[2], d = h[3], e = h[4], f = h[5], g = h[6], hh = h[7];
        for (int i = 0; i < 64; ++i) {
            const std::uint32_t t1 = hh + (rotr(e, 6) ^ rotr(e, 11) ^ rotr(e, 25)) + ((e & f) ^ (~e & g)) + k[i] + w[i];
            const std::uint32_t t2 = (rotr(a, 2) ^ rotr(a, 13) ^ rotr(a, 22)) + ((a & b) ^ (a & c) ^ (b & c));
            hh = g; g = f; f = e; e = d + t1; d = c; c = b; b = a; a = t1 + t2;
        }
        h[0] += a; h[1] += b; h[2] += c; h[3] += d; h[4] += e; h[5] += f; h[6] += g; h[7] += hh;
    }
    static const char* hex = "0123456789abcdef";
    std::string out;
    for (std::uint32_t v : h)
        for (int i = 28; i >= 0; i -= 4) out += hex[(v >> i) & 15];
    return out;
}

// The page rule of chat@3 and speech@1: from cursor, at most max_deltas
// items within max_bytes of their encoding, a larger first item alone.
template <class Item, class Size>
std::vector<Item> page(const std::vector<Item>& items, std::int64_t cursor, std::int64_t max_deltas, std::int64_t max_bytes, Size size) {
    std::vector<Item> out;
    std::int64_t bytes = 0;
    for (auto i = static_cast<std::size_t>(cursor); i < items.size() && static_cast<std::int64_t>(out.size()) < max_deltas; ++i) {
        bytes += size(items[i]);
        if (!out.empty() && bytes > max_bytes) break;
        out.push_back(items[i]);
    }
    return out;
}

// Operations by id, the newest kKeptOperations of them.
template <class Operation>
class Operations {
public:
    std::string add(const char* prefix, Operation op) {
        std::lock_guard<std::mutex> lock(mu_);
        const std::string id = std::string(prefix) + "-" + std::to_string(++next_);
        ops_[id] = std::move(op);
        order_.push_back(id);
        if (order_.size() > kKeptOperations) {
            ops_.erase(order_.front());
            order_.pop_front();
        }
        return id;
    }
    bool find(const std::string& id, Operation& op) const {
        std::lock_guard<std::mutex> lock(mu_);
        auto it = ops_.find(id);
        if (it == ops_.end()) return false;
        op = it->second;
        return true;
    }

private:
    mutable std::mutex mu_;
    std::map<std::string, Operation> ops_;
    std::deque<std::string> order_;
    std::uint64_t next_ = 0;
};

// history_epoch is this process's chat@3 history epoch: 128 random bits,
// new at every start, so an identity the engine admitted before a restart is
// never taken for one of this run.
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

// ChatRun is one chat request: the events its worker has produced so far.
// The worker adds them under mu and wakes every waiting observe.
struct ChatRun {
    std::mutex mu;
    std::condition_variable changed;
    std::vector<api::ChatEvent> events;
    bool ended = false;
    bool stop = false;

    void add(api::ChatEvent e) {
        std::lock_guard<std::mutex> lock(mu);
        e.sequence = static_cast<std::int64_t>(events.size());
        ended = e.end.has_value();
        events.push_back(std::move(e));
        changed.notify_all();
    }
};

// The model: the words of the model file's first line, each but the first
// with the space before it, read once in main.
std::vector<std::string> g_words;

// safetensors_text is the "text" value of a .safetensors file's header
// metadata: the file starts with the header's length as 8 little-endian
// bytes, then the header as JSON. This template reads only a plain string
// value; a real engine uses a JSON reader.
bool safetensors_text(std::ifstream& file, std::string& text) {
    unsigned char size[8];
    if (!file.read(reinterpret_cast<char*>(size), 8)) return false;
    std::uint64_t n = 0;
    for (int i = 7; i >= 0; --i) n = (n << 8) | size[i];
    if (n == 0 || n > (1u << 20)) return false;
    std::string header(static_cast<std::size_t>(n), '\0');
    if (!file.read(&header[0], static_cast<std::streamsize>(n))) return false;
    const std::string key = "\"text\":\"";
    const std::size_t at = header.find(key);
    if (at == std::string::npos) return false;
    const std::size_t end = header.find('"', at + key.size());
    if (end == std::string::npos) return false;
    text = header.substr(at + key.size(), end - at - key.size());
    return true;
}

// load_model reads the model's line into g_words, in upper case when loud:
// the "text" of a .safetensors file, or else the first line of the file. It
// returns an error message, or "" on success.
std::string load_model(const char* path, bool loud) {
    std::ifstream file(path, std::ios::binary);
    if (!file) return std::string("cannot read the model file ") + path;
    std::string line;
    const std::string name = path;
    const std::string suffix = ".safetensors";
    if (name.size() > suffix.size() && name.compare(name.size() - suffix.size(), suffix.size(), suffix) == 0) {
        if (!safetensors_text(file, line)) return std::string("the model file ") + path + " holds no \"text\" in its header";
    } else if (!std::getline(file, line)) {
        return std::string("cannot read the model file ") + path;
    }
    if (!line.empty() && line.back() == '\r') line.pop_back();
    if (loud)
        for (char& c : line) c = static_cast<char>(std::toupper(static_cast<unsigned char>(c)));
    std::string word;
    for (char c : line) {
        if (c == ' ' && !word.empty()) {
            g_words.push_back(word);
            word = " ";
        } else if (c != ' ' || !word.empty()) {
            word += c;
        }
    }
    if (!word.empty() && word != " ") g_words.push_back(word);
    if (g_words.empty()) return std::string("the model file ") + path + " has an empty first line";
    return "";
}

// kStreamPace is the pause between two pieces of the example's reply. It is
// what makes the answer visibly stream, as a model's tokens do.
constexpr std::chrono::milliseconds kStreamPace{100};

// answer is the worker of one request. It produces the reply in pieces, one
// every kStreamPace, as a model produces tokens, and ends cancelled as soon as
// cancel sets stop.
void answer(std::shared_ptr<ChatRun> run, std::int64_t input) {
    std::int64_t output = 0;
    api::ChatUsage usage;
    usage.input = input;
    for (const std::string& text : g_words) {
        {
            std::unique_lock<std::mutex> lock(run->mu);
            if (run->changed.wait_for(lock, kStreamPace, [&] { return run->stop; })) break;
        }
        api::ChatEvent e;
        e.kind = api::ChatEventKind::Part;
        api::ChatPart part;
        part.kind = api::ChatPartKind::Text;
        part.text = text;
        e.part = part;
        run->add(e);
        ++output;
    }
    usage.output = output;
    api::ChatResult result;
    result.usage = usage;
    bool stopped;
    {
        std::lock_guard<std::mutex> lock(run->mu);
        stopped = run->stop;
    }
    if (stopped) {
        result.outcome = api::ChatResultOutcome::Cancelled;
    } else {
        api::ChatEvent end_block;
        end_block.kind = api::ChatEventKind::BlockEnd;
        end_block.block_end = api::ChatBlockEnd{};
        run->add(end_block);
        api::ChatEvent used;
        used.kind = api::ChatEventKind::Usage;
        used.usage = usage;
        run->add(used);
        result.outcome = api::ChatResultOutcome::Completed;
        result.finish_reason = "stop";
    }
    api::ChatEvent end;
    end.kind = api::ChatEventKind::End;
    end.end = result;
    run->add(end);
}

class ChatEngine : public api::ChatV3 {
public:
    // The window chat@3 callers read before their first Start: this
    // process's epoch, and how long it keeps a request and its result.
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
    // start admits the request and hands it to a worker thread; the answer
    // arrives through observe.
    api::ChatAdmission start(const api::RequestV3& request) override {
        auto run = std::make_shared<ChatRun>();
        std::thread(answer, run, static_cast<std::int64_t>(request.content.messages.size())).detach();
        api::ChatAdmission admission;
        admission.outcome = api::ChatStartOutcome::Accepted;
        admission.request = operations_.add("chat", run);
        admission.server = kProgram;
        admission.model = request.target.model.empty() ? kProgram : request.target.model;
        admission.retention_ms = kRetentionMs;
        admission.idle_ms = kIdleMs;
        admission.retained_deltas = kRetained;
        return admission;
    }
    // observe answers the events from cursor on. When there are none yet, it
    // waits up to wait_ms for the worker's next one. at_end is set once the
    // page holds the end event.
    api::ChatPage observe(const std::string& request, const std::int64_t& cursor, const std::int64_t& max_deltas,
                          const std::int64_t& max_bytes, const std::int64_t& wait_ms) override {
        api::ChatPage result;
        std::shared_ptr<ChatRun> run;
        if (!operations_.find(request, run)) {
            result.outcome = api::PageOutcome::Unknown;
            result.next = cursor < 0 ? 0 : cursor;
            return result;
        }
        if (cursor < 0) {
            result.outcome = api::PageOutcome::Invalid;
            return result;
        }
        std::unique_lock<std::mutex> lock(run->mu);
        run->changed.wait_for(lock, std::chrono::milliseconds(wait_ms),
                              [&] { return static_cast<std::int64_t>(run->events.size()) > cursor || run->ended; });
        result.outcome = api::PageOutcome::Page;
        result.events = page(run->events, cursor, max_deltas, max_bytes,
                             [](const api::ChatEvent& e) { return static_cast<std::int64_t>((e.part ? e.part->text.size() : 0) + 128); });
        result.next = cursor + static_cast<std::int64_t>(result.events.size());
        result.at_end = run->ended && result.next >= static_cast<std::int64_t>(run->events.size());
        return result;
    }
    // cancel stops the worker. The request ends with a cancelled end event,
    // which observe delivers.
    api::ChatCancellation cancel(const std::string& request) override {
        api::ChatCancellation result;
        std::shared_ptr<ChatRun> run;
        if (!operations_.find(request, run)) {
            result.outcome = api::CancelOutcome::Unknown;
            return result;
        }
        std::lock_guard<std::mutex> lock(run->mu);
        if (run->ended) {
            result.outcome = api::CancelOutcome::Ended;
            result.result_outcome = run->events.back().end->outcome;
            return result;
        }
        run->stop = true;
        run->changed.notify_all();
        result.outcome = api::CancelOutcome::Cancelled;
        result.result_outcome = api::ChatResultOutcome::Cancelled;
        return result;
    }

private:
    const std::string epoch_ = history_epoch();
    Operations<std::shared_ptr<ChatRun>> operations_;
};

class SpeechEngine : public api::Speech {
public:
    api::Admission start(const api::SpeechRequest& request) override {
        api::Admission admission;
        const bool wav = request.format == api::SpeechFormat::Wav;
        if (!wav && request.format != api::SpeechFormat::Pcm) {
            admission.outcome = api::StartOutcome::UnsupportedFeature;
            admission.reason = "format";
            return admission;
        }
        if (request.text.empty()) {
            admission.outcome = api::StartOutcome::Invalid;
            admission.reason = "text";
            return admission;
        }
        std::int64_t characters = 0;
        for (unsigned char c : request.text)
            if ((c & 0xC0) != 0x80) ++characters;
        const std::vector<std::uint8_t> audio = tone(characters, wav);

        std::vector<api::Delta> deltas;
        for (std::size_t at = 0; at < audio.size(); at += kChunkBytes) {
            api::Delta d;
            d.sequence = static_cast<std::int64_t>(deltas.size());
            d.kind = api::DeltaKind::Audio;
            api::AudioChunk chunk;
            chunk.index = static_cast<std::int64_t>(deltas.size());
            chunk.data.assign(audio.begin() + static_cast<std::ptrdiff_t>(at),
                              audio.begin() + static_cast<std::ptrdiff_t>(std::min(audio.size(), at + kChunkBytes)));
            d.audio = chunk;
            deltas.push_back(std::move(d));
        }
        api::SpeechReply reply;
        reply.outcome = api::ReplyOutcome::Completed;
        reply.delivery.digest = "sha256:" + sha256_hex(audio);
        reply.delivery.media_type = wav ? "audio/wav" : "audio/pcm";
        reply.delivery.size = static_cast<std::int64_t>(audio.size());
        reply.delivery.location = "local";
        reply.characters = characters;
        reply.host = kProgram;
        reply.model = request.model;
        api::Delta end;
        end.sequence = static_cast<std::int64_t>(deltas.size());
        end.kind = api::DeltaKind::End;
        end.speech_end = reply;
        deltas.push_back(std::move(end));

        admission.outcome = api::StartOutcome::Accepted;
        admission.operation = operations_.add("speech", std::move(deltas));
        admission.host = kProgram;
        admission.model = request.model;
        admission.retention_ms = kRetentionMs;
        admission.idle_ms = kIdleMs;
        admission.retained_deltas = kRetained;
        return admission;
    }
    // An engine resolves no caller's selection policy; the runtime resolves
    // it and calls start with the chosen model.
    api::Admission start_by_policy(const std::string&, const api::SpeechRequest&) override {
        api::Admission admission;
        admission.outcome = api::StartOutcome::Unavailable;
        admission.reason = "selection:unavailable";
        return admission;
    }
    api::DeltaPage observe(const std::string& operation, const std::int64_t& cursor, const std::int64_t& max_deltas,
                           const std::int64_t& max_bytes, const std::int64_t&) override {
        api::DeltaPage result;
        std::vector<api::Delta> deltas;
        if (!operations_.find(operation, deltas)) {
            result.outcome = api::PageOutcome::Unknown;
            result.next = cursor < 0 ? 0 : cursor;
            return result;
        }
        if (cursor < 0) {
            result.outcome = api::PageOutcome::Invalid;
            return result;
        }
        result.outcome = api::PageOutcome::Page;
        result.deltas = page(deltas, cursor, max_deltas, max_bytes, [](const api::Delta& d) {
            return static_cast<std::int64_t>((d.audio ? (d.audio->data.size() + 2) / 3 * 4 : 0) + 256);
        });
        result.next = cursor + static_cast<std::int64_t>(result.deltas.size());
        result.at_end = result.next >= static_cast<std::int64_t>(deltas.size());
        return result;
    }
    api::Cancellation cancel(const std::string& operation) override {
        api::Cancellation result;
        std::vector<api::Delta> deltas;
        if (!operations_.find(operation, deltas)) {
            result.outcome = api::CancelOutcome::Unknown;
            return result;
        }
        result.outcome = api::CancelOutcome::Ended;
        result.reply_outcome = api::ReplyOutcome::Completed;
        return result;
    }

private:
    // A 440 Hz tone at 16 kHz, mono, 16-bit, 60 ms per character between one
    // and six seconds; WAV adds its 44-byte header.
    static std::vector<std::uint8_t> tone(std::int64_t characters, bool wav) {
        constexpr std::uint32_t rate = 16000;
        const std::int64_t ms = std::min<std::int64_t>(6000, std::max<std::int64_t>(1000, characters * 60));
        const auto samples = static_cast<std::uint32_t>(rate * ms / 1000);
        const std::uint32_t data_bytes = samples * 2;
        std::vector<std::uint8_t> out;
        auto u32 = [&](std::uint32_t v) { for (int i = 0; i < 4; ++i) out.push_back(static_cast<std::uint8_t>(v >> (8 * i))); };
        auto u16 = [&](std::uint16_t v) { out.push_back(static_cast<std::uint8_t>(v)); out.push_back(static_cast<std::uint8_t>(v >> 8)); };
        if (wav) {
            out.insert(out.end(), {'R', 'I', 'F', 'F'});
            u32(36 + data_bytes);
            out.insert(out.end(), {'W', 'A', 'V', 'E', 'f', 'm', 't', ' '});
            u32(16); u16(1); u16(1); u32(rate); u32(rate * 2); u16(2); u16(16);
            out.insert(out.end(), {'d', 'a', 't', 'a'});
            u32(data_bytes);
        }
        for (std::uint32_t i = 0; i < samples; ++i)
            u16(static_cast<std::uint16_t>(static_cast<std::int16_t>(8000.0 * std::sin(2.0 * 3.14159265358979 * 440.0 * i / rate))));
        return out;
    }

    Operations<std::vector<api::Delta>> operations_;
};
}  // namespace

int main(int argc, char** argv) {
    const char* endpoint = nullptr;
    const char* model = nullptr;
    std::string mood = "plain";
    for (int i = 1; i + 1 < argc; ++i) {
        if (std::strcmp(argv[i], "--endpoint") == 0) endpoint = argv[i + 1];
        if (std::strcmp(argv[i], "--model") == 0) model = argv[i + 1];
        if (std::strcmp(argv[i], "--mood") == 0) mood = argv[i + 1];
    }
    if (!endpoint) {
        std::fprintf(stderr, "usage: %s --endpoint oa-endpoint:<N> [--model <file>] [--mood plain|loud]\n", kProgram);
        return 2;
    }
    // The model file of the build sits beside the program.
    std::string beside = argv[0];
    beside = beside.substr(0, beside.find_last_of("\\/") + 1) + "engine-template-words.txt";
    if (!model) model = beside.c_str();
    if (mood != "plain" && mood != "loud") {
        std::fprintf(stderr, "%s: there is no mood %s; choose plain or loud\n", kProgram, mood.c_str());
        return 2;
    }
    if (const std::string problem = load_model(model, mood == "loud"); !problem.empty()) {
        std::fprintf(stderr, "%s: %s\n", kProgram, problem.c_str());
        return 2;
    }
    try {
        abstraction::ipc::ReceiverOptions options;
        options.log = [](const std::string& line) { std::fprintf(stderr, "%s\n", line.c_str()); };
        // The generated dispatchers read the caller's timeout_ms.
        options.capabilities = abstraction::ipc::kCapabilityTimeout;
        abstraction::ipc::Receiver receiver(endpoint, options);
        ChatEngine chat;
        SpeechEngine speech;
        api::ChatV3Dispatcher chat_dispatcher(chat);
        api::SpeechDispatcher speech_dispatcher(speech);
        abstraction::ipc::ReceiverHandlers handlers;
        // Each frame goes to the dispatcher of the service it names;
        // endpoint@1 and @2 Describe list both, and any other service reads
        // unknown_service. A handler reads the caller's deadline and its
        // connection's close through api::call_context().
        handlers.watched = [&](std::string_view frame, const std::atomic<bool>& closed) -> std::string {
            const std::string service = api::detail::service_payload(frame).service;
            if (service == "abstraction.inference/speech@1") return speech_dispatcher.exchange_frame(frame, &closed);
            if (service == api::kEndpointContract || service == api::kEndpointV2Contract)
                return api::describe_endpoint(frame, kProgram, kVersion, chat_dispatcher, speech_dispatcher);
            return chat_dispatcher.exchange_frame(frame, &closed);
        };
        receiver.serve(handlers);
    } catch (const std::exception& e) {
        std::fprintf(stderr, "%s: %s\n", kProgram, e.what());
        return 3;
    }
    return 0;
}

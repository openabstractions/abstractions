// Makes every case of abstraction-inference/testdata/short-calls.json through
// the generated C++ short calls (inference and asks) and embed@1 client at the stand-in's endpoint,
// over the shared abstraction_ipc FrameTransport, and prints one CASE line per
// case (the cases file's "about" says how). The runner hands the cases over as
// cases.tsv, one tab-separated line each: name, call, model, text, text_bytes,
// inputs (joined by U+001F) and cancel_after_ms.
//
//   short_call_consumer <cases.tsv> <endpoint>
#include <abstraction/asks/recipes/asks_recipes.h>
#include <abstraction/inference/recipes/inference_recipes.h>
#include <abstraction/ipc/frame.hpp>

#include <chrono>
#include <cstdio>
#include <exception>
#include <fstream>
#include <map>
#include <sstream>
#include <string>
#include <thread>
#include <vector>

namespace api = abstraction::inference::api;
namespace recipes = abstraction::inference::recipes;
namespace ipc = abstraction::ipc;
namespace asks = abstraction::asks;

namespace {

std::vector<std::string> split(const std::string& line, char by) {
    std::vector<std::string> out;
    std::string field;
    std::istringstream in(line);
    while (std::getline(in, field, by)) out.push_back(field);
    if (!line.empty() && line.back() == by) out.emplace_back();
    return out;
}

std::string quote(const std::string& text) {
    std::string out = "\"";
    for (unsigned char c : text) {
        if (c == '"') out += "\\\"";
        else if (c == '\\') out += "\\\\";
        else if (c < 0x20) {
            char buf[8];
            std::snprintf(buf, sizeof buf, "\\u%04x", c);
            out += buf;
        } else out += static_cast<char>(c);
    }
    return out + "\"";
}

struct Explained {
    std::string what;
    bool cancelled = false;
    bool too_large = false;
};

// The error's own text, and whether the caller's cancellation or the
// receiver's size refusal ended it.
Explained explain(std::exception_ptr error) {
    try {
        std::rethrow_exception(error);
    } catch (const ipc::FrameError& e) {
        return {e.what(), e.status == ipc::Status::Cancelled, e.status == ipc::Status::TooLarge};
    } catch (const std::exception& e) {
        return {e.what()};
    }
}

std::map<std::string, std::string> run(const std::string& endpoint, const std::vector<std::string>& f) {
    const std::string& call = f[1];
    const std::string& model = f[2];
    const long bytes = std::stol(f[4].empty() ? "0" : f[4]);
    const std::string text = bytes > 0 ? std::string(static_cast<std::size_t>(bytes), 'a') : f[3];
    const long cancel_after = std::stol(f[6].empty() ? "0" : f[6]);
    ipc::CancellationSource source;
    std::thread canceller;
    if (cancel_after > 0)
        canceller = std::thread([source, cancel_after] {
            std::this_thread::sleep_for(std::chrono::milliseconds(cancel_after));
            source.cancel();
        });
    auto transport = ipc::FrameTransport(endpoint, 20000).with_cancellation(source.token());
    std::map<std::string, std::string> observed;
    try {
        if (call == "Answer") {
            recipes::AnswerInput in;
            in.request.identity.key = "case-" + model;
            for (auto& c : in.request.identity.key)
                if (c == '/') c = '-';
            in.request.identity.history_epoch = "stand-in";
            in.request.target.model = model;
            api::ChatInputPart part;
            part.kind = api::PartKind::Text;
            part.text = text;
            api::ChatMessage message;
            message.role = api::Role::User;
            message.parts.push_back(part);
            in.request.content.messages.push_back(message);
            const auto out = recipes::answer(transport, in);
            std::string joined;
            for (const auto& p : out.parts)
                if (p) joined += p->text;
            observed["answer"] = quote(joined);
            observed["parts"] = std::to_string(out.parts.size());
            if (out.result) observed["outcome"] = quote(std::string(api::wire_name(out.result->outcome)));
        } else if (call == "Picture") {
            recipes::PictureInput in;
            in.request.target.model = model;
            in.request.content.mode = api::ImageMode::Generate;
            in.request.content.prompt = text;
            in.request.content.size = "auto";
            in.request.content.count = 1;
            const auto out = recipes::picture(transport, in);
            observed["images"] = std::to_string(out.images.size());
            if (out.reply) observed["outcome"] = quote(std::string(api::wire_name(out.reply->outcome)));
        } else if (call == "Speak") {
            recipes::SpeakInput in;
            in.request.model = model;
            in.request.voice = "stand-in";
            in.request.text = text;
            in.request.format = api::SpeechFormat::Wav;
            const auto out = recipes::speak(transport, in);
            std::string audio;
            for (const auto& c : out.chunks)
                if (c) audio.append(c->data.begin(), c->data.end());
            observed["audio"] = quote(audio);
            observed["chunks"] = std::to_string(out.chunks.size());
            if (out.reply) observed["outcome"] = quote(std::string(api::wire_name(out.reply->outcome)));
        } else if (call == "Transcribe") {
            recipes::TranscribeInput in;
            in.request.model = model;
            in.request.audio_digest = "sha256:" + std::string(64, '0');
            in.request.media_type = "audio/wav";
            in.request.timestamps = api::TimestampMode::Segment;
            const auto out = recipes::transcribe(transport, in);
            std::string joined;
            for (const auto& s : out.segments)
                if (s) joined += s->text;
            observed["transcript"] = quote(joined);
            observed["segments"] = std::to_string(out.segments.size());
            if (out.reply) observed["outcome"] = quote(std::string(api::wire_name(out.reply->outcome)));
        } else if (call == "Embed") {
            api::EmbedRequest request;
            request.model = model;
            request.inputs = split(f[5], '\x1f');
            const auto out = api::EmbedderClient<ipc::FrameTransport>(transport).embed(request);
            observed["vectors"] = std::to_string(out.vectors.size());
            observed["dimensions"] = std::to_string(out.dimensions);
            observed["outcome"] = quote(std::string(api::wire_name(out.outcome)));
        } else if (call == "AwaitPermission") {
            // The model names the question; "-" names none.
            asks::recipes::AwaitPermissionInput in;
            in.question = model == "-" ? "" : model;
            const auto out = asks::recipes::await_permission(transport, in);
            observed["state"] = quote(std::string(asks::api::wire_name(out.state)));
        } else {
            throw std::runtime_error("the case names call " + call);
        }
    } catch (const recipes::StepError& e) {
        observed["failed"] = "true";
        const Explained x = e.error ? explain(e.error) : Explained{e.what()};
        observed["cause"] = quote(e.cause.empty() ? x.what : e.cause);
        if (x.cancelled) observed["cancelled"] = "true";
        if (x.too_large) observed["too_large"] = "true";
    } catch (const asks::recipes::StepError& e) {
        observed["failed"] = "true";
        const Explained x = e.error ? explain(e.error) : Explained{e.what()};
        observed["cause"] = quote(e.cause.empty() ? x.what : e.cause);
        if (x.cancelled) observed["cancelled"] = "true";
        if (x.too_large) observed["too_large"] = "true";
    } catch (...) {
        observed["failed"] = "true";
        const Explained x = explain(std::current_exception());
        observed["cause"] = quote(x.what);
        if (x.cancelled) observed["cancelled"] = "true";
        if (x.too_large) observed["too_large"] = "true";
    }
    if (canceller.joinable()) canceller.join();
    return observed;
}

}  // namespace

int main(int argc, char** argv) {
    if (argc != 3) {
        std::printf("short_call_consumer <cases.tsv> <endpoint>\n");
        return argc == 2 && std::string(argv[1]) == "--help" ? 0 : 2;
    }
    std::ifstream table(argv[1], std::ios::binary);
    std::string line;
    while (std::getline(table, line)) {
        if (line.empty()) continue;
        const auto f = split(line, '\t');
        if (f.size() < 7) {
            std::fprintf(stderr, "short_call_consumer: a cases.tsv line has %zu fields\n", f.size());
            return 2;
        }
        const auto observed = run(argv[2], f);
        std::string body;
        for (const auto& [k, v] : observed) body += (body.empty() ? "" : ", ") + quote(k) + ": " + v;
        std::printf("CASE\t%s\t{%s}\n", f[0].c_str(), body.c_str());
        std::fflush(stdout);
    }
    return 0;
}

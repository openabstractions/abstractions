// sd-oa-engine: OA's stable-diffusion.cpp engine program.
// It serves abstraction.inference/image@1 and video@1 over OA IPC on
// the endpoint its launcher passes as --oa-endpoint oa-endpoint:<N>, and
// abstraction.storage/content-reader@1 over the results it holds. It opens no
// port and writes no file.
//
// One sd.cpp context is loaded at start from the model set's parts:
// --diffusion-model, --text-encoder, --vae and the optional --audio-vae and
// --upscaler, each a part as modelhost expands {part:<role>}. The launch's
// preset (steps, guidance, sampler, sizes, rates and decoder switches) comes
// from the remaining arguments; no request field overrides it.
//
// Work runs one operation at a time, in arrival order, on one worker thread.
// A completed picture is a PNG and a completed clip an MJPEG AVI, held in
// memory by digest (media.hpp) until a newer result needs the room, the
// operation's Cancel, or the end of its retention.
#include <abstraction/ipc/receiver.hpp>
#include <abstraction/inference/api/rec.h>

#include "media.hpp"
#include "parts.hpp"

#include "media_io.h"
#include "stable-diffusion.h"

#include <algorithm>
#include <atomic>
#include <chrono>
#include <cmath>
#include <condition_variable>
#include <cstdint>
#include <cstdio>
#include <cstring>
#include <deque>
#include <functional>
#include <map>
#include <memory>
#include <mutex>
#include <optional>
#include <random>
#include <string>
#include <thread>
#include <vector>

namespace api = abstraction::inference::api;
using sd_oa::Media;
using sd_oa::MediaReader;
using sd_oa::MediaStore;

namespace {
constexpr const char* kProgram = "stable-diffusion.cpp";
constexpr const char* kVersion = "master-843-462d675-oa.2";
// An ended image operation stays observable this long; a video operation's
// request_id is held for a day after it ends.
constexpr std::int64_t kImageRetentionMs = 600000, kVideoRetentionMs = 86400000;
constexpr std::int64_t kImageIdleMs = 60000, kRetainedDeltas = 256;
constexpr std::size_t kMaxPromptBytes = 32768;
using Clock = std::chrono::steady_clock;

// The launch: the model set's parts and the preset.
struct Options {
    std::string endpoint, diffusion_model, text_encoder, vae, audio_vae, upscaler;
    int steps = 0;
    std::optional<float> cfg_scale, guidance, flow_shift;
    std::string sampling_method, scheduler, max_vram;
    int image_width = 1024, image_height = 1024, video_width = 832, video_height = 480;
    int fps = 16, frame_step = 4, max_frames = 121, threads = 0;
    bool diffusion_fa = false, vae_tiling = false, temporal_tiling = false, verbose = false;
};

bool parse_size(const std::string& text, int& width, int& height) {
    const auto x = text.find('x');
    if (x == std::string::npos || x == 0 || x + 1 >= text.size() || x > 5 || text.size() - x - 1 > 5) return false;
    for (std::size_t i = 0; i < text.size(); ++i)
        if (i != x && (text[i] < '0' || text[i] > '9')) return false;
    width = std::stoi(text.substr(0, x));
    height = std::stoi(text.substr(x + 1));
    return width > 0 && height > 0;
}

// The arguments, or a message naming the first one refused.
std::string parse_options(int argc, char** argv, Options& o) {
    std::map<std::string, std::string*> strings = {
        {"--oa-endpoint", &o.endpoint},     {"--diffusion-model", &o.diffusion_model}, {"--text-encoder", &o.text_encoder},
        {"--vae", &o.vae},                  {"--audio-vae", &o.audio_vae},             {"--upscaler", &o.upscaler},
        {"--sampling-method", &o.sampling_method}, {"--scheduler", &o.scheduler},      {"--max-vram", &o.max_vram}};
    std::map<std::string, int*> ints = {{"--steps", &o.steps},       {"--fps", &o.fps},         {"--frame-step", &o.frame_step},
                                        {"--max-frames", &o.max_frames}, {"--threads", &o.threads}};
    std::map<std::string, std::optional<float>*> floats = {
        {"--cfg-scale", &o.cfg_scale}, {"--guidance", &o.guidance}, {"--flow-shift", &o.flow_shift}};
    std::map<std::string, bool*> flags = {{"--diffusion-fa", &o.diffusion_fa}, {"--vae-tiling", &o.vae_tiling},
                                          {"--temporal-tiling", &o.temporal_tiling}, {"-v", &o.verbose}};
    for (int i = 1; i < argc; ++i) {
        const std::string name = argv[i];
        if (auto f = flags.find(name); f != flags.end()) {
            *f->second = true;
            continue;
        }
        if (i + 1 >= argc) return name + " needs a value";
        const std::string value = argv[++i];
        try {
            if (auto s = strings.find(name); s != strings.end()) {
                *s->second = value;
            } else if (auto n = ints.find(name); n != ints.end()) {
                std::size_t used = 0;
                *n->second = std::stoi(value, &used);
                if (used != value.size() || *n->second < 0) return name + " is a count: " + value;
            } else if (auto r = floats.find(name); r != floats.end()) {
                std::size_t used = 0;
                *r->second = std::stof(value, &used);
                if (used != value.size() || !std::isfinite(**r->second)) return name + " is a number: " + value;
            } else if (name == "--image-size") {
                if (!parse_size(value, o.image_width, o.image_height)) return name + " is WIDTHxHEIGHT: " + value;
            } else if (name == "--video-size") {
                if (!parse_size(value, o.video_width, o.video_height)) return name + " is WIDTHxHEIGHT: " + value;
            } else {
                return "unknown argument " + name;
            }
        } catch (const std::exception&) {
            return name + " has a malformed value: " + value;
        }
    }
    if (o.endpoint.empty()) return "--oa-endpoint is required";
    if (o.diffusion_model.empty() || o.text_encoder.empty() || o.vae.empty())
        return "--diffusion-model, --text-encoder and --vae are required";
    if (!o.sampling_method.empty() && str_to_sample_method(o.sampling_method.c_str()) == SAMPLE_METHOD_COUNT)
        return "--sampling-method names no sampler: " + o.sampling_method;
    if (!o.scheduler.empty() && str_to_scheduler(o.scheduler.c_str()) == SCHEDULER_COUNT)
        return "--scheduler names no scheduler: " + o.scheduler;
    if (o.fps < 1 || o.fps > 120 || o.frame_step < 1 || o.max_frames < 1) return "--fps, --frame-step and --max-frames are positive";
    return {};
}

// A random id prefix per process, so an id from an earlier run reads unknown.
std::string process_epoch() {
    std::random_device random;
    char out[9];
    std::snprintf(out, sizeof out, "%08x", static_cast<unsigned>(random()));
    return out;
}

void log_line(const char* text) {
    std::fputs(text, stderr);
    const std::size_t n = std::strlen(text);
    if (n == 0 || text[n - 1] != '\n') std::fputc('\n', stderr);
    std::fflush(stderr);
}

enum class Kind { Image, Video };
enum class State { Queued, Generating, Completed, Failed, Cancelled };

// One image or video operation.
struct Operation {
    std::string id;
    Kind kind = Kind::Image;
    std::string model, prompt, request_id;
    int width = 0, height = 0, count = 1, frames = 0, fps = 0;
    std::int64_t seed = 0;
    State state = State::Queued;
    int step = 0, steps = 0;
    std::int64_t percent = 0;
    api::ReplyOutcome outcome = api::ReplyOutcome::Completed;
    std::string reason;
    std::vector<api::Delta> deltas;           // image: progress, results, end
    std::vector<api::Delivery> deliveries;    // the held results
    bool cancel = false;
    std::string cancel_reason;
    int observers = 0;
    Clock::time_point touched = Clock::now(), ended{};
};

api::Delivery delivery_of(const Media& m) {
    api::Delivery d;
    d.digest = m.digest;
    d.media_type = m.media_type;
    d.size = static_cast<std::int64_t>(m.bytes->size());
    d.location = "local";
    return d;
}

class Engine {
public:
    Engine(Options options, MediaStore& store) : o_(std::move(options)), store_(store), epoch_(process_epoch()) {}

    // Loads the model set, then runs operations until stop(). Answers false
    // when the model set does not load; on_failed has been called then.
    bool run(const std::function<void()>& on_failed) {
        // A part lent as oa-loan:<N> is received before sd.cpp opens it.
        for (const std::string* part : {&o_.diffusion_model, &o_.text_encoder, &o_.vae, &o_.audio_vae, &o_.upscaler}) {
            sd_oa::Region region;
            std::string why;
            if (!part->empty() && !sd_oa::open_part(*part, &region, &why)) {
                log_line(("sd-oa-engine: " + why).c_str());
                std::lock_guard<std::mutex> lock(mu_);
                failed_ = "the model set did not load";
                for (auto& op : queue_) finish(*op, State::Failed, api::ReplyOutcome::Unavailable, "upstream:load");
                queue_.clear();
                cv_.notify_all();
                on_failed();
                return false;
            }
        }
        sd_ctx_params_t p;
        sd_ctx_params_init(&p);
        p.diffusion_model_path = o_.diffusion_model.c_str();
        if (sd_oa::text_encoder_kind(o_.text_encoder) == sd_oa::TextEncoder::T5)
            p.t5xxl_path = o_.text_encoder.c_str();
        else
            p.llm_path = o_.text_encoder.c_str();
        p.vae_path = o_.vae.c_str();
        if (!o_.audio_vae.empty()) p.audio_vae_path = o_.audio_vae.c_str();
        if (!o_.max_vram.empty()) p.max_vram = o_.max_vram.c_str();
        if (o_.threads > 0) p.n_threads = o_.threads;
        p.diffusion_flash_attn = o_.diffusion_fa;
        sd_ctx_t* ctx = new_sd_ctx(&p);
        {
            std::lock_guard<std::mutex> lock(mu_);
            if (!ctx) {
                failed_ = "the model set did not load";
                for (auto& op : queue_) finish(*op, State::Failed, api::ReplyOutcome::Unavailable, "upstream:load");
                queue_.clear();
                cv_.notify_all();
            } else {
                ctx_ = ctx;
                image_ = sd_ctx_supports_image_generation(ctx);
                video_ = sd_ctx_supports_video_generation(ctx);
            }
        }
        if (!ctx) {
            log_line("sd-oa-engine: the model set did not load");
            on_failed();
            return false;
        }
        log_line(image_ ? "sd-oa-engine: ready for images" : "sd-oa-engine: ready for video");
        sd_set_progress_callback(&Engine::on_progress, this);
        for (;;) {
            std::shared_ptr<Operation> op;
            {
                std::unique_lock<std::mutex> lock(mu_);
                cv_.wait(lock, [&] { return stopping_ || !queue_.empty(); });
                if (stopping_) break;
                op = queue_.front();
                queue_.pop_front();
                if (op->kind == Kind::Image && idle(*op)) {
                    finish(*op, State::Cancelled, api::ReplyOutcome::Cancelled, "idle");
                    continue;
                }
                op->state = State::Generating;
                current_ = op;
                cv_.notify_all();
            }
            std::vector<Media> results;
            std::string failure;
            if (op->kind == Kind::Image ? !image_ : !video_)
                failure = op->kind == Kind::Image ? "feature:image" : "feature:video";
            else if (op->kind == Kind::Image)
                failure = generate_images(*op, results);
            else
                failure = generate_clip(*op, results);
            std::lock_guard<std::mutex> lock(mu_);
            current_.reset();
            if (op->cancel) {
                for (const auto& m : results) store_.drop(m.digest);
                finish(*op, State::Cancelled, api::ReplyOutcome::Cancelled, op->cancel_reason);
            } else if (failure.rfind("feature:", 0) == 0) {
                finish(*op, State::Failed, api::ReplyOutcome::UnsupportedFeature, failure);
            } else if (!failure.empty()) {
                for (const auto& m : results) store_.drop(m.digest);
                finish(*op, State::Failed, api::ReplyOutcome::Unavailable, failure);
            } else {
                for (std::size_t i = 0; i < results.size(); ++i) {
                    op->deliveries.push_back(delivery_of(results[i]));
                    if (op->kind == Kind::Image) {
                        api::Delta d;
                        d.kind = api::DeltaKind::ImageResult;
                        api::ImageResult r;
                        r.index = static_cast<std::int64_t>(i);
                        r.delivery = op->deliveries.back();
                        d.image_result = r;
                        add(*op, std::move(d));
                    }
                }
                finish(*op, State::Completed, api::ReplyOutcome::Completed, "");
            }
        }
        std::lock_guard<std::mutex> lock(mu_);
        free_sd_ctx(ctx_);
        ctx_ = nullptr;
        return true;
    }

    // Ends run() after the operation in progress stops.
    void stop() {
        std::lock_guard<std::mutex> lock(mu_);
        stopping_ = true;
        if (ctx_ && current_) sd_cancel_generation(ctx_, SD_CANCEL_ALL);
        cv_.notify_all();
    }

    std::pair<bool, std::string> ready() const {
        std::lock_guard<std::mutex> lock(mu_);
        if (!failed_.empty()) return {false, failed_};
        if (!ctx_) return {false, "loading the model set"};
        return {true, std::string()};
    }

    // --- image@1 -------------------------------------------------------------

    api::Admission start_image(const api::ImageRequest& r) {
        api::Admission a;
        auto refuse = [&](api::StartOutcome outcome, std::string reason) {
            a.outcome = outcome;
            a.reason = std::move(reason);
            return a;
        };
        if (r.mode == api::ImageMode::Edit) return refuse(api::StartOutcome::UnsupportedFeature, "feature:edit");
        if (r.prompt.empty() || r.prompt.size() > kMaxPromptBytes) return refuse(api::StartOutcome::Invalid, "prompt");
        if (r.count < 1 || r.count > 10) return refuse(api::StartOutcome::Invalid, "count");
        if (!r.image_digest.empty() || !r.mask_digest.empty()) return refuse(api::StartOutcome::Invalid, "image_digest");
        if (!r.required_extensions.empty())
            return refuse(api::StartOutcome::UnsupportedFeature, "extension:" + r.required_extensions.front());
        int width = o_.image_width, height = o_.image_height;
        if (r.size != "auto" && (!parse_size(r.size, width, height) || width > 4096 || height > 4096))
            return refuse(api::StartOutcome::Invalid, "size");
        auto op = std::make_shared<Operation>();
        op->kind = Kind::Image;
        op->model = r.model;
        op->prompt = r.prompt;
        op->width = width;
        op->height = height;
        op->count = static_cast<int>(r.count);
        op->seed = random_seed();
        if (const auto refused = admit(op); !refused.empty()) return refuse(api::StartOutcome::Unavailable, refused);
        a.outcome = api::StartOutcome::Accepted;
        a.operation = op->id;
        a.host = kProgram;
        a.model = r.model;
        a.retention_ms = kImageRetentionMs;
        a.idle_ms = kImageIdleMs;
        a.retained_deltas = kRetainedDeltas;
        return a;
    }

    api::DeltaPage observe_image(const std::string& id, std::int64_t cursor, std::int64_t max_deltas, std::int64_t max_bytes,
                                 std::int64_t wait_ms) {
        api::DeltaPage page;
        page.next = cursor < 0 ? 0 : cursor;
        std::unique_lock<std::mutex> lock(mu_);
        expire();
        auto op = find(id, Kind::Image);
        if (!op) {
            page.outcome = api::PageOutcome::Unknown;
            return page;
        }
        if (cursor < 0 || max_deltas < 1 || max_deltas > 256 || max_bytes < 1 || max_bytes > 65536 || wait_ms < 0 || wait_ms > 30000) {
            page.outcome = api::PageOutcome::Invalid;
            page.next = cursor;
            return page;
        }
        ++op->observers;
        op->touched = Clock::now();
        auto deadline = Clock::now() + std::chrono::milliseconds(wait_ms);
        if (const auto left = api::call_context().remaining(); left && Clock::now() + *left < deadline) deadline = Clock::now() + *left;
        cv_.wait_until(lock, deadline, [&] { return static_cast<std::int64_t>(op->deltas.size()) > cursor || ended(*op); });
        --op->observers;
        op->touched = Clock::now();
        page.outcome = api::PageOutcome::Page;
        std::int64_t bytes = 0;
        for (auto i = static_cast<std::size_t>(cursor); i < op->deltas.size() && static_cast<std::int64_t>(page.deltas.size()) < max_deltas; ++i) {
            bytes += 512;
            if (!page.deltas.empty() && bytes > max_bytes) break;
            page.deltas.push_back(op->deltas[i]);
        }
        page.next = cursor + static_cast<std::int64_t>(page.deltas.size());
        page.at_end = ended(*op) && page.next >= static_cast<std::int64_t>(op->deltas.size());
        return page;
    }

    // --- video@1 -------------------------------------------------------------

    api::VideoAdmission start_video(const api::VideoRequest& r) {
        api::VideoAdmission a;
        auto refuse = [&](api::StartOutcome outcome, std::string reason) {
            a.outcome = outcome;
            a.reason = std::move(reason);
            return a;
        };
        if (r.request_id.empty() || r.request_id.size() > 128) return refuse(api::StartOutcome::Invalid, "request_id");
        {
            std::lock_guard<std::mutex> lock(mu_);
            expire();
            if (auto held = requests_.find(r.request_id); held != requests_.end()) {
                a.outcome = api::StartOutcome::Accepted;
                a.operation = held->second;
                a.retention_ms = kVideoRetentionMs;
                return a;
            }
        }
        if (r.prompt.empty() || r.prompt.size() > kMaxPromptBytes) return refuse(api::StartOutcome::Invalid, "prompt");
        if (!r.image_digest.empty()) return refuse(api::StartOutcome::Invalid, "content:unknown");
        if (!r.required_extensions.empty())
            return refuse(api::StartOutcome::UnsupportedFeature, "extension:" + r.required_extensions.front());
        int width = o_.video_width, height = o_.video_height;
        if (r.size != "auto" && (!parse_size(r.size, width, height) || width < 64 || height < 64 || width > 4096 ||
                                 height > 4096 || width % 8 != 0 || height % 8 != 0))
            return refuse(api::StartOutcome::Invalid, "size");
        if (r.duration_ms < 1 || r.duration_ms > 600000) return refuse(api::StartOutcome::Invalid, "duration_ms");
        if (r.fps < 0 || r.fps > 120) return refuse(api::StartOutcome::Invalid, "fps");
        if (r.seed < 0 || r.seed > (std::int64_t(1) << 53)) return refuse(api::StartOutcome::Invalid, "seed");
        const int fps = r.fps == 0 ? o_.fps : static_cast<int>(r.fps);
        // sd.cpp makes step*n+1 frames for a model whose latent frame holds
        // step frames; the count is the nearest such at or above the asked.
        const std::int64_t asked = std::max<std::int64_t>(1, (r.duration_ms * fps + 999) / 1000);
        const std::int64_t frames = (asked - 1 + o_.frame_step - 1) / o_.frame_step * o_.frame_step + 1;
        if (frames > o_.max_frames) return refuse(api::StartOutcome::Invalid, "duration_ms");
        auto op = std::make_shared<Operation>();
        op->kind = Kind::Video;
        op->model = r.model;
        op->prompt = r.prompt;
        op->request_id = r.request_id;
        op->width = width;
        op->height = height;
        op->frames = static_cast<int>(frames);
        op->fps = fps;
        op->seed = r.seed != 0 ? r.seed : random_seed();
        if (const auto refused = admit(op); !refused.empty()) return refuse(api::StartOutcome::Unavailable, refused);
        a.outcome = api::StartOutcome::Accepted;
        a.operation = op->id;
        a.retention_ms = kVideoRetentionMs;
        return a;
    }

    api::VideoObservation observe_video(const std::string& id) {
        api::VideoObservation v;
        std::lock_guard<std::mutex> lock(mu_);
        expire();
        auto op = find(id, Kind::Video);
        if (!op) {
            v.status = api::VideoState::Unknown;
            return v;
        }
        switch (op->state) {
            case State::Queued: {
                v.status = api::VideoState::Queued;
                std::int64_t position = current_ ? 1 : 0;
                for (const auto& q : queue_) {
                    ++position;
                    if (q == op) break;
                }
                v.queue_position = position;
                break;
            }
            case State::Generating:
                v.status = api::VideoState::Generating;
                if (op->steps > 0 && op->step >= 1 && op->step <= op->steps) {
                    v.step = op->step;
                    v.steps = op->steps;
                }
                break;
            case State::Completed:
                v.status = api::VideoState::Completed;
                v.delivery = op->deliveries.front();
                break;
            case State::Failed:
                v.status = api::VideoState::Failed;
                v.reason = op->reason;
                break;
            case State::Cancelled:
                v.status = api::VideoState::Cancelled;
                break;
        }
        return v;
    }

    // --- Timing of a picture ------------------------------------------------

    // The engine records no wait of its own: a visible picture reads
    // available without load_ms, an id longer than 128 bytes invalid.
    api::TimingRead timing(const std::string& id) {
        api::TimingRead t;
        if (id.empty() || id.size() > 128) {
            t.outcome = api::TimingOutcome::Invalid;
            return t;
        }
        std::lock_guard<std::mutex> lock(mu_);
        expire();
        if (!find(id, Kind::Image)) {
            t.outcome = api::TimingOutcome::Unknown;
            return t;
        }
        t.outcome = api::TimingOutcome::Available;
        t.timing = api::Timing{};
        return t;
    }

    // --- Cancel of either ----------------------------------------------------

    api::Cancellation cancel(const std::string& id, Kind kind) {
        api::Cancellation c;
        std::lock_guard<std::mutex> lock(mu_);
        expire();
        auto op = find(id, kind);
        if (!op) {
            c.outcome = api::CancelOutcome::Unknown;
            return c;
        }
        // The relay has its bytes or never will: a Cancel drops the results.
        for (const auto& d : op->deliveries) store_.drop(d.digest);
        if (ended(*op)) {
            c.outcome = api::CancelOutcome::Ended;
            c.reply_outcome = op->outcome;
            return c;
        }
        c.outcome = api::CancelOutcome::Cancelled;
        c.reply_outcome = api::ReplyOutcome::Cancelled;
        if (op->state == State::Queued) {
            queue_.erase(std::remove(queue_.begin(), queue_.end(), op), queue_.end());
            finish(*op, State::Cancelled, api::ReplyOutcome::Cancelled, "cancel");
            return c;
        }
        op->cancel = true;
        op->cancel_reason = "cancel";
        sd_cancel_generation(ctx_, SD_CANCEL_ALL);
        return c;
    }

private:
    static void on_progress(int step, int steps, float, void* data) { static_cast<Engine*>(data)->progress(step, steps); }

    void progress(int step, int steps) {
        std::lock_guard<std::mutex> lock(mu_);
        if (!current_ || steps <= 0) return;
        Operation& op = *current_;
        op.step = std::clamp(step, 1, steps);
        op.steps = steps;
        if (op.kind == Kind::Image) {
            if (idle(op) && !op.cancel) {
                op.cancel = true;
                op.cancel_reason = "idle";
                sd_cancel_generation(ctx_, SD_CANCEL_ALL);
            }
            const std::int64_t percent = std::clamp<std::int64_t>(std::int64_t(op.step) * 100 / steps, 1, 100);
            if (percent != op.percent && static_cast<std::int64_t>(op.deltas.size()) < kRetainedDeltas - 32) {
                op.percent = percent;
                api::Delta d;
                d.kind = api::DeltaKind::ImageProgress;
                api::ImageProgress p;
                p.percent = percent;
                p.message = "step " + std::to_string(op.step) + " of " + std::to_string(steps);
                d.image_progress = p;
                add(op, std::move(d));
            }
        }
        cv_.notify_all();
    }

    void sample(sd_sample_params_t& s) const {
        if (o_.steps > 0) s.sample_steps = o_.steps;
        if (o_.cfg_scale) s.guidance.txt_cfg = *o_.cfg_scale;
        if (o_.guidance) s.guidance.distilled_guidance = *o_.guidance;
        if (o_.flow_shift) s.flow_shift = *o_.flow_shift;
        if (!o_.sampling_method.empty()) s.sample_method = str_to_sample_method(o_.sampling_method.c_str());
        if (!o_.scheduler.empty()) s.scheduler = str_to_scheduler(o_.scheduler.c_str());
    }

    // Runs on the worker; answers a failure reason or empty.
    std::string generate_images(const Operation& op, std::vector<Media>& results) {
        sd_img_gen_params_t g;
        sd_img_gen_params_init(&g);
        g.prompt = op.prompt.c_str();
        g.negative_prompt = "";
        g.width = op.width;
        g.height = op.height;
        g.seed = op.seed;
        g.batch_count = op.count;
        sample(g.sample_params);
        g.vae_tiling_params.enabled = o_.vae_tiling;
        sd_image_t* images = nullptr;
        int n = 0;
        const bool ok = generate_image(ctx_, &g, &images, &n);
        std::string failure = ok && n == op.count ? "" : "upstream:generation";
        for (int i = 0; i < n && failure.empty(); ++i) {
            const sd_image_t& img = images[i];
            std::vector<std::uint8_t> png;
            if (img.data)
                png = encode_image_to_vector(EncodedImageFormat::PNG, img.data, static_cast<int>(img.width),
                                             static_cast<int>(img.height), static_cast<int>(img.channel));
            if (png.empty())
                failure = "upstream:encode";
            else
                results.push_back(store_.put(std::move(png), "image/png"));
        }
        free_sd_images(images, n);
        return failure;
    }

    std::string generate_clip(const Operation& op, std::vector<Media>& results) {
        sd_vid_gen_params_t v;
        sd_vid_gen_params_init(&v);
        v.prompt = op.prompt.c_str();
        v.negative_prompt = "";
        v.width = op.width;
        v.height = op.height;
        v.seed = op.seed;
        v.video_frames = op.frames;
        v.fps = op.fps;
        sample(v.sample_params);
        v.vae_tiling_params.enabled = o_.vae_tiling;
        v.vae_tiling_params.temporal_tiling = o_.temporal_tiling;
        sd_image_t* frames = nullptr;
        int n = 0;
        sd_audio_t* audio = nullptr;
        const bool ok = generate_video(ctx_, &v, &frames, &n, &audio);
        std::string failure = ok && n > 0 ? "" : "upstream:generation";
        if (failure.empty()) {
            // AVI, as this build writes; WebM waits for libwebm (README.md).
            auto avi = create_mjpg_avi_from_sd_images_to_vector(frames, n, op.fps, 90, audio);
            if (avi.empty())
                failure = "upstream:encode";
            else
                results.push_back(store_.put(std::move(avi), "video/avi"));
        }
        free_sd_images(frames, n);
        free_sd_audio(audio);
        return failure;
    }

    std::int64_t random_seed() {
        std::lock_guard<std::mutex> lock(seed_mu_);
        return static_cast<std::int64_t>(rng_() % ((std::uint64_t(1) << 53) - 1)) + 1;
    }

    // Queues op under a new id; answers a refusal reason or empty.
    std::string admit(const std::shared_ptr<Operation>& op) {
        std::lock_guard<std::mutex> lock(mu_);
        expire();
        if (!failed_.empty()) return "upstream:load";
        op->id = std::string(op->kind == Kind::Image ? "image-" : "video-") + epoch_ + "-" + std::to_string(++next_);
        ops_[op->id] = op;
        if (op->kind == Kind::Video) requests_[op->request_id] = op->id;
        queue_.push_back(op);
        cv_.notify_all();
        return {};
    }

    std::shared_ptr<Operation> find(const std::string& id, Kind kind) {
        auto it = ops_.find(id);
        return it == ops_.end() || it->second->kind != kind ? nullptr : it->second;
    }

    static bool ended(const Operation& op) {
        return op.state == State::Completed || op.state == State::Failed || op.state == State::Cancelled;
    }

    bool idle(const Operation& op) const {
        return op.observers == 0 && Clock::now() - op.touched >= std::chrono::milliseconds(kImageIdleMs);
    }

    void add(Operation& op, api::Delta d) {
        d.sequence = static_cast<std::int64_t>(op.deltas.size());
        op.deltas.push_back(std::move(d));
    }

    void finish(Operation& op, State state, api::ReplyOutcome outcome, const std::string& reason) {
        op.state = state;
        op.outcome = outcome;
        op.reason = reason;
        op.ended = Clock::now();
        if (op.kind == Kind::Image) {
            api::Delta d;
            d.kind = api::DeltaKind::End;
            api::ImageReply reply;
            reply.outcome = outcome;
            reply.reason = reason;
            if (outcome == api::ReplyOutcome::Completed) {
                reply.deliveries = op.deliveries;
                reply.images = static_cast<std::int64_t>(op.deliveries.size());
            }
            reply.host = kProgram;
            reply.model = op.model;
            d.image_end = reply;
            add(op, std::move(d));
        }
        cv_.notify_all();
    }

    // Retires ended operations past their retention and drops their results;
    // runs at every call, so no timer runs.
    void expire() {
        const auto now = Clock::now();
        for (auto it = ops_.begin(); it != ops_.end();) {
            const Operation& op = *it->second;
            const auto keep = std::chrono::milliseconds(op.kind == Kind::Image ? kImageRetentionMs : kVideoRetentionMs);
            if (ended(op) && now - op.ended >= keep) {
                for (const auto& d : op.deliveries) store_.drop(d.digest);
                if (op.kind == Kind::Video) requests_.erase(op.request_id);
                it = ops_.erase(it);
            } else {
                ++it;
            }
        }
    }

    const Options o_;
    MediaStore& store_;
    const std::string epoch_;
    mutable std::mutex mu_;
    std::condition_variable cv_;
    sd_ctx_t* ctx_ = nullptr;
    bool image_ = false, video_ = false, stopping_ = false;
    std::string failed_;
    std::map<std::string, std::shared_ptr<Operation>> ops_;
    std::map<std::string, std::string> requests_;
    std::deque<std::shared_ptr<Operation>> queue_;
    std::shared_ptr<Operation> current_;
    std::uint64_t next_ = 0;
    std::mutex seed_mu_;
    std::mt19937_64 rng_{std::random_device{}()};
};

// image@1 and video@1 over the one engine; each reports the engine's
// readiness to endpoint Describe.
class ImageService : public api::Image {
public:
    explicit ImageService(Engine& e) : e_(e) {}
    std::pair<bool, std::string> ready() const { return e_.ready(); }
    api::Admission start(const api::ImageRequest& r) override { return e_.start_image(r); }
    api::DeltaPage observe(const std::string& op, const std::int64_t& cursor, const std::int64_t& max_deltas,
                           const std::int64_t& max_bytes, const std::int64_t& wait_ms) override {
        return e_.observe_image(op, cursor, max_deltas, max_bytes, wait_ms);
    }
    api::Cancellation cancel(const std::string& op) override { return e_.cancel(op, Kind::Image); }
    api::TimingRead get_timing(const std::string& op) override { return e_.timing(op); }

private:
    Engine& e_;
};

class VideoService : public api::Video {
public:
    explicit VideoService(Engine& e) : e_(e) {}
    std::pair<bool, std::string> ready() const { return e_.ready(); }
    api::VideoAdmission start(const api::VideoRequest& r) override { return e_.start_video(r); }
    api::VideoObservation observe(const std::string& op) override { return e_.observe_video(op); }
    api::Cancellation cancel(const std::string& op) override { return e_.cancel(op, Kind::Video); }

private:
    Engine& e_;
};

bool verbose_log = false;

void on_sd_log(sd_log_level_t level, const char* text, void*) {
    if (level == SD_LOG_DEBUG && !verbose_log) return;
    if (text) log_line(text);
}
}  // namespace

int main(int argc, char** argv) {
    Options options;
    if (const std::string refused = parse_options(argc, argv, options); !refused.empty()) {
        std::fprintf(stderr, "sd-oa-engine: %s\n", refused.c_str());
        return 2;
    }
    verbose_log = options.verbose;
    sd_set_log_callback(on_sd_log, nullptr);
    try {
        abstraction::ipc::ReceiverOptions receiver_options;
        receiver_options.log = [](const std::string& line) { log_line(line.c_str()); };
        // The generated dispatchers read the caller's timeout_ms.
        receiver_options.capabilities = abstraction::ipc::kCapabilityTimeout;
        abstraction::ipc::Receiver receiver(options.endpoint, receiver_options);
        MediaStore store;
        Engine engine(options, store);
        ImageService image(engine);
        VideoService video(engine);
        MediaReader reader(store);
        api::ImageDispatcher image_dispatcher(image);
        api::VideoDispatcher video_dispatcher(video);
        sd_oa::content::ContentReaderDispatcher reader_dispatcher(reader);
        std::atomic<bool> loaded{true};
        std::thread worker([&] { loaded = engine.run([&] { receiver.stop(); }); });
        abstraction::ipc::ReceiverHandlers handlers;
        // Each frame goes to the dispatcher of the service it names;
        // endpoint@1 and @2 Describe list all three.
        handlers.watched = [&](std::string_view frame, const std::atomic<bool>& closed) -> std::string {
            const std::string service = api::detail::service_payload(frame).service;
            if (service == "abstraction.inference/video@1") return video_dispatcher.exchange_frame(frame, &closed);
            if (service == "abstraction.storage/content-reader@1") return reader_dispatcher.exchange_frame(frame, &closed);
            if (service == api::kEndpointContract || service == api::kEndpointV2Contract)
                return api::describe_endpoint(frame, kProgram, kVersion, image_dispatcher, video_dispatcher, reader_dispatcher);
            return image_dispatcher.exchange_frame(frame, &closed);
        };
        try {
            receiver.serve(handlers);
        } catch (...) {
            engine.stop();
            worker.join();
            throw;
        }
        engine.stop();
        worker.join();
        if (!loaded) return 3;
    } catch (const std::exception& e) {
        std::fprintf(stderr, "sd-oa-engine: %s\n", e.what());
        return 3;
    }
    return 0;
}

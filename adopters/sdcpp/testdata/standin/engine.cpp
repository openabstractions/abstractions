// A stand-in for OA's sd.cpp picture engine. It serves
// abstraction.inference/image@1 and abstraction.inference/video@1 on the
// endpoint its launcher passes as --oa-endpoint oa-endpoint:<N>, and
// abstraction.storage/content-reader@1 over the media it holds, through the generated dispatchers,
// abstraction/ipc/receiver.hpp and the engine's own media store. Every
// picture is one fixed PNG pixel and every video one fixed MP4 file-type
// box; it reads no model, and every other argument pair is read and left.
#include <abstraction/ipc/receiver.hpp>
#include <abstraction/inference/api/rec.h>

#include "../../engine/media.hpp"

#include <cstdio>
#include <cstring>
#include <map>
#include <mutex>
#include <string>
#include <vector>

namespace api = abstraction::inference::api;

namespace {
constexpr const char* kProgram = "sd-standin-engine";
constexpr std::int64_t kRetentionMs = 60000;

// One red pixel as a PNG.
const std::vector<std::uint8_t> kPixel = {
    0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52, 0x00, 0x00, 0x00, 0x01,
    0x00, 0x00, 0x00, 0x01, 0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53, 0xde, 0x00, 0x00, 0x00, 0x0c, 0x49, 0x44, 0x41,
    0x54, 0x08, 0xd7, 0x63, 0xf8, 0xcf, 0xc0, 0x00, 0x00, 0x03, 0x01, 0x01, 0x00, 0x18, 0xdd, 0x8d, 0xb0, 0x00, 0x00, 0x00,
    0x00, 0x49, 0x45, 0x4e, 0x44, 0xae, 0x42, 0x60, 0x82};

// An MP4 file-type box alone.
const std::vector<std::uint8_t> kVideo = {0x00, 0x00, 0x00, 0x14, 0x66, 0x74, 0x79, 0x70, 0x69, 0x73,
                                          0x6f, 0x6d, 0x00, 0x00, 0x02, 0x00, 0x69, 0x73, 0x6f, 0x6d};

class VideoEngine : public api::Video {
public:
    explicit VideoEngine(sd_oa::MediaStore& store) : store_(store) {}
    api::VideoAdmission start(const api::VideoRequest&) override {
        const sd_oa::Media m = store_.put(kVideo, "video/mp4");
        api::Delivery d;
        d.digest = m.digest;
        d.media_type = m.media_type;
        d.size = static_cast<std::int64_t>(kVideo.size());
        d.location = "local";
        std::lock_guard<std::mutex> lock(mu_);
        api::VideoAdmission a;
        a.outcome = api::StartOutcome::Accepted;
        a.operation = "video-" + std::to_string(ops_.size() + 1);
        a.retention_ms = kRetentionMs;
        ops_[a.operation] = d;
        return a;
    }
    api::VideoObservation observe(const std::string& op) override {
        api::VideoObservation o;
        std::lock_guard<std::mutex> lock(mu_);
        auto it = ops_.find(op);
        if (it == ops_.end()) {
            o.status = api::VideoState::Unknown;
            return o;
        }
        o.status = api::VideoState::Completed;
        o.delivery = it->second;
        return o;
    }
    api::Cancellation cancel(const std::string&) override {
        api::Cancellation c;
        c.outcome = api::CancelOutcome::Ended;
        return c;
    }

private:
    sd_oa::MediaStore& store_;
    std::mutex mu_;
    std::map<std::string, api::Delivery> ops_;
};

class ImageEngine : public api::Image {
public:
    explicit ImageEngine(sd_oa::MediaStore& store) : store_(store) {}
    api::Admission start(const api::ImageRequest& r) override {
        api::Admission a;
        if (r.count != 1) {
            a.outcome = api::StartOutcome::Invalid;
            a.reason = "count";
            return a;
        }
        const sd_oa::Media m = store_.put(kPixel, "image/png");
        api::Delivery d;
        d.digest = m.digest;
        d.media_type = m.media_type;
        d.size = static_cast<std::int64_t>(kPixel.size());
        d.location = "local";
        std::vector<api::Delta> deltas(2);
        deltas[0].sequence = 0;
        deltas[0].kind = api::DeltaKind::ImageResult;
        api::ImageResult result;
        result.delivery = d;
        deltas[0].image_result = result;
        deltas[1].sequence = 1;
        deltas[1].kind = api::DeltaKind::End;
        api::ImageReply reply;
        reply.outcome = api::ReplyOutcome::Completed;
        reply.deliveries = {d};
        reply.images = 1;
        reply.host = kProgram;
        reply.model = r.model;
        deltas[1].image_end = reply;
        std::lock_guard<std::mutex> lock(mu_);
        a.outcome = api::StartOutcome::Accepted;
        a.operation = "image-" + std::to_string(ops_.size() + 1);
        a.host = kProgram;
        a.model = r.model;
        a.retention_ms = kRetentionMs;
        a.idle_ms = kRetentionMs;
        a.retained_deltas = 16;
        ops_[a.operation] = std::move(deltas);
        return a;
    }
    api::DeltaPage observe(const std::string& op, const std::int64_t& cursor, const std::int64_t&, const std::int64_t&,
                           const std::int64_t&) override {
        api::DeltaPage page;
        std::lock_guard<std::mutex> lock(mu_);
        auto it = ops_.find(op);
        if (it == ops_.end()) {
            page.outcome = api::PageOutcome::Unknown;
            return page;
        }
        page.outcome = api::PageOutcome::Page;
        for (auto i = static_cast<std::size_t>(cursor < 0 ? 0 : cursor); i < it->second.size(); ++i) page.deltas.push_back(it->second[i]);
        page.next = static_cast<std::int64_t>(it->second.size());
        page.at_end = true;
        return page;
    }
    api::Cancellation cancel(const std::string&) override {
        api::Cancellation c;
        c.outcome = api::CancelOutcome::Ended;
        return c;
    }

    api::TimingRead get_timing(const std::string& op) override {
        api::TimingRead t;
        if (op.empty() || op.size() > 128) {
            t.outcome = api::TimingOutcome::Invalid;
            return t;
        }
        std::lock_guard<std::mutex> lock(mu_);
        if (ops_.find(op) == ops_.end()) {
            t.outcome = api::TimingOutcome::Unknown;
            return t;
        }
        t.outcome = api::TimingOutcome::Available;
        t.timing = api::Timing{};
        return t;
    }

private:
    sd_oa::MediaStore& store_;
    std::mutex mu_;
    std::map<std::string, std::vector<api::Delta>> ops_;
};
}  // namespace

int main(int argc, char** argv) {
    std::string endpoint;
    for (int i = 1; i + 1 < argc; i += 2)
        if (std::strcmp(argv[i], "--oa-endpoint") == 0) endpoint = argv[i + 1];
    if (endpoint.empty()) return 2;
    try {
        abstraction::ipc::ReceiverOptions options;
        options.log = [](const std::string& line) { std::fprintf(stderr, "%s\n", line.c_str()); };
        options.capabilities = abstraction::ipc::kCapabilityTimeout;
        abstraction::ipc::Receiver receiver(endpoint, options);
        sd_oa::MediaStore store;
        ImageEngine image(store);
        VideoEngine video(store);
        sd_oa::MediaReader reader(store);
        api::ImageDispatcher image_dispatcher(image);
        api::VideoDispatcher video_dispatcher(video);
        sd_oa::content::ContentReaderDispatcher reader_dispatcher(reader);
        abstraction::ipc::ReceiverHandlers handlers;
        handlers.watched = [&](std::string_view frame, const std::atomic<bool>& closed) -> std::string {
            const std::string service = api::detail::service_payload(frame).service;
            if (service == "abstraction.storage/content-reader@1") return reader_dispatcher.exchange_frame(frame, &closed);
            if (service == "abstraction.inference/video@1") return video_dispatcher.exchange_frame(frame, &closed);
            if (service == api::kEndpointContract || service == api::kEndpointV2Contract)
                return api::describe_endpoint(frame, kProgram, "0.1.0", image_dispatcher, video_dispatcher, reader_dispatcher);
            return image_dispatcher.exchange_frame(frame, &closed);
        };
        receiver.serve(handlers);
    } catch (const std::exception& e) {
        std::fprintf(stderr, "%s: %s\n", kProgram, e.what());
        return 3;
    }
    return 0;
}

#pragma once
// sd-oa-engine's results in memory and abstraction.storage/content-reader@1
// over them. A completed picture (PNG) or clip (AVI) is held by its canonical
// sha256:<hex> digest and never written to disk; the image Delivery and the
// VideoObservation delivery name that digest, and modelhost's relay pulls the
// bytes with Open, Read and Close. The engine serves reads of exactly the
// digests it holds and refuses every other digest.
#include <abstraction/storage/content/rec.h>

#include <chrono>
#include <cstdint>
#include <deque>
#include <map>
#include <memory>
#include <mutex>
#include <optional>
#include <set>
#include <string>
#include <vector>

namespace sd_oa {

namespace content = abstraction::storage::content;
using Bytes = std::shared_ptr<const std::vector<std::uint8_t>>;

// SHA-256 (FIPS 180-4).
inline std::string sha256_hex(const std::vector<std::uint8_t>& data) {
    static const std::uint32_t k[64] = {
        0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5, 0xd807aa98, 0x12835b01,
        0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174, 0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc,
        0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da, 0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147,
        0x06ca6351, 0x14292967, 0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
        0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070, 0x19a4c116, 0x1e376c08,
        0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3, 0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208,
        0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2};
    std::uint32_t h[8] = {0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19};
    auto rotr = [](std::uint32_t x, int n) { return (x >> n) | (x << (32 - n)); };
    auto block = [&](const std::uint8_t* m) {
        std::uint32_t w[64];
        for (int i = 0; i < 16; ++i)
            w[i] = (std::uint32_t(m[4 * i]) << 24) | (std::uint32_t(m[4 * i + 1]) << 16) | (std::uint32_t(m[4 * i + 2]) << 8) | m[4 * i + 3];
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
    };
    const std::size_t whole = data.size() / 64 * 64;
    for (std::size_t at = 0; at < whole; at += 64) block(data.data() + at);
    std::vector<std::uint8_t> tail(data.begin() + static_cast<std::ptrdiff_t>(whole), data.end());
    const std::uint64_t bits = static_cast<std::uint64_t>(data.size()) * 8;
    tail.push_back(0x80);
    while (tail.size() % 64 != 56) tail.push_back(0);
    for (int i = 7; i >= 0; --i) tail.push_back(static_cast<std::uint8_t>(bits >> (i * 8)));
    for (std::size_t at = 0; at < tail.size(); at += 64) block(tail.data() + at);
    static const char* hex = "0123456789abcdef";
    std::string out;
    for (std::uint32_t v : h)
        for (int i = 28; i >= 0; i -= 4) out += hex[(v >> i) & 15];
    return out;
}

// Whether digest is canonical: sha256: and 64 lower-case hexadecimal digits.
inline bool canonical_digest(const std::string& digest) {
    if (digest.size() != 71 || digest.compare(0, 7, "sha256:") != 0) return false;
    for (std::size_t i = 7; i < digest.size(); ++i) {
        const char c = digest[i];
        if (!((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f'))) return false;
    }
    return true;
}

// One held result.
struct Media {
    std::string digest;
    std::string media_type;
    Bytes bytes;
};

// The newest results, at most kKept of them and kKeptBytes in all; an older
// result leaves when a newer one needs its room. An operation's Cancel and
// its retention's end drop its results at once.
class MediaStore {
public:
    static constexpr std::size_t kKept = 8;
    static constexpr std::size_t kKeptBytes = std::size_t(1) << 30;

    Media put(std::vector<std::uint8_t> data, const std::string& media_type) {
        Media m;
        m.digest = "sha256:" + sha256_hex(data);
        m.media_type = media_type;
        m.bytes = std::make_shared<const std::vector<std::uint8_t>>(std::move(data));
        std::lock_guard<std::mutex> lock(mu_);
        if (held_.count(m.digest) == 0) {
            order_.push_back(m.digest);
            bytes_ += m.bytes->size();
        }
        held_[m.digest] = m;
        while (order_.size() > 1 && (order_.size() > kKept || bytes_ > kKeptBytes)) erase(order_.front());
        return m;
    }
    std::optional<Media> find(const std::string& digest) const {
        std::lock_guard<std::mutex> lock(mu_);
        auto it = held_.find(digest);
        if (it == held_.end()) return std::nullopt;
        return it->second;
    }
    void drop(const std::string& digest) {
        std::lock_guard<std::mutex> lock(mu_);
        erase(digest);
    }

private:
    void erase(const std::string& digest) {
        auto it = held_.find(digest);
        if (it == held_.end()) return;
        bytes_ -= it->second.bytes->size();
        held_.erase(it);
        for (auto o = order_.begin(); o != order_.end(); ++o)
            if (*o == digest) {
                order_.erase(o);
                break;
            }
    }

    mutable std::mutex mu_;
    std::map<std::string, Media> held_;
    std::deque<std::string> order_;
    std::size_t bytes_ = 0;
};

// content-reader@1 over the store. The engine admits only its launcher, so
// every handle belongs to that one scope: at most kHandles open, each closed
// after kIdle without a call. An open handle keeps its bytes readable after
// the store drops the result.
class MediaReader : public content::ContentReader {
public:
    static constexpr std::size_t kHandles = 8;
    static constexpr std::chrono::seconds kIdle{30};
    static constexpr std::int64_t kMaxRead = 65536;

    explicit MediaReader(const MediaStore& store) : store_(store) {}

    content::OpenResult open(const std::string& digest) override {
        content::OpenResult r;
        if (!canonical_digest(digest)) {
            r.outcome = content::OpenOutcome::Invalid;
            return r;
        }
        const auto media = store_.find(digest);
        if (!media) {
            r.outcome = content::OpenOutcome::NotFound;
            return r;
        }
        std::lock_guard<std::mutex> lock(mu_);
        expire();
        if (handles_.size() >= kHandles) {
            r.outcome = content::OpenOutcome::Exhausted;
            return r;
        }
        const std::string handle = "content-" + std::to_string(++next_);
        handles_[handle] = Handle{media->bytes, Clock::now()};
        r.outcome = content::OpenOutcome::Opened;
        content::Resource resource;
        resource.handle = handle;
        resource.digest = digest;
        resource.size = static_cast<std::int64_t>(media->bytes->size());
        resource.verification = content::Verification::Unverified;
        r.resource = resource;
        return r;
    }
    content::ReadResult read(const std::string& handle, const std::int64_t& offset, const std::int64_t& max_bytes) override {
        content::ReadResult r;
        std::lock_guard<std::mutex> lock(mu_);
        expire();
        auto it = handles_.find(handle);
        if (it == handles_.end()) {
            r.outcome = content::ReadOutcome::Gap;
            return r;
        }
        it->second.used = Clock::now();
        const auto total = static_cast<std::int64_t>(it->second.bytes->size());
        if (offset < 0 || offset > total || max_bytes < 1 || max_bytes > kMaxRead) {
            r.outcome = content::ReadOutcome::Invalid;
            return r;
        }
        const std::int64_t end = std::min(total, offset + max_bytes);
        content::Chunk chunk;
        chunk.offset = offset;
        chunk.total = total;
        chunk.data.assign(it->second.bytes->begin() + offset, it->second.bytes->begin() + end);
        chunk.eof = end == total;
        r.outcome = content::ReadOutcome::Data;
        r.chunk = std::move(chunk);
        return r;
    }
    content::CloseResult close(const std::string& handle) override {
        content::CloseResult r;
        std::lock_guard<std::mutex> lock(mu_);
        expire();
        r.outcome = handles_.erase(handle) ? content::CloseOutcome::Closed : content::CloseOutcome::Gap;
        return r;
    }
    content::MissingResult missing(const std::vector<std::string>& digests) override {
        content::MissingResult r;
        std::set<std::string> seen;
        for (const auto& d : digests) {
            if (!canonical_digest(d)) {
                r.outcome = content::MissingOutcome::Invalid;
                r.missing.clear();
                return r;
            }
            if (seen.insert(d).second && !store_.find(d)) r.missing.push_back(d);
        }
        r.outcome = content::MissingOutcome::Answered;
        return r;
    }

private:
    using Clock = std::chrono::steady_clock;
    struct Handle {
        Bytes bytes;
        Clock::time_point used;
    };
    // Closes the handles idle for kIdle; runs at every call, so no timer runs.
    void expire() {
        const auto now = Clock::now();
        for (auto it = handles_.begin(); it != handles_.end();)
            it = now - it->second.used >= kIdle ? handles_.erase(it) : std::next(it);
    }

    const MediaStore& store_;
    std::mutex mu_;
    std::map<std::string, Handle> handles_;
    std::uint64_t next_ = 0;
};

}  // namespace sd_oa

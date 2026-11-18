#pragma once
// The model parts sd-oa-engine takes.
// A part arrives as a path, which modelhost expands from {part:<role>}, or as
// a mapping loan, oa-loan:<N>: an inherited handle carrying one encoded
// storage Loan (abstraction.storage/lend@2). open_part is the one place that
// turns a part argument into readable bytes. A loan is received once through
// OA's generated C code (loan.c); its mapped region is named to sd.cpp under
// the argument itself (sd_set_memory_file), and sd.cpp reads the tensors
// from it in place.
#include "stable-diffusion.h"

#include <cstdint>
#include <cstdio>
#include <cstring>
#include <map>
#include <mutex>
#include <string>

// loan.c, compiled as C against OA's generated C loan code.
extern "C" int sd_oa_receive_loan(std::int64_t handle, const void** data, std::uint64_t* size, const char** why);

namespace sd_oa {

// A part's bytes: a region of a received loan, or none for a path.
struct Region {
    const unsigned char* data = nullptr;
    std::uint64_t size = 0;
};

namespace loan_detail {
constexpr char kPrefix[] = "oa-loan:";

inline bool named(const std::string& part) { return part.compare(0, sizeof(kPrefix) - 1, kPrefix) == 0; }

// The decimal handle after the prefix: 1 to 19 digits, at most INT64_MAX.
inline bool handle(const std::string& part, std::int64_t* out) {
    const std::size_t start = sizeof(kPrefix) - 1, n = part.size() - start;
    if (!named(part) || n == 0 || n > 19) return false;
    std::uint64_t v = 0;
    for (std::size_t i = start; i < part.size(); ++i) {
        if (part[i] < '0' || part[i] > '9') return false;
        v = v * 10 + static_cast<std::uint64_t>(part[i] - '0');
    }
    if (v > static_cast<std::uint64_t>(INT64_MAX)) return false;
    *out = static_cast<std::int64_t>(v);
    return true;
}

// One loan per handle, received once: the receipt closes the handle.
struct Entry {
    Region region;
    std::string refusal;
};

inline std::map<std::int64_t, Entry>& loans() {
    static auto* m = new std::map<std::int64_t, Entry>();
    return *m;
}
inline std::mutex& mu() {
    static std::mutex m;
    return m;
}
}  // namespace loan_detail

// open_part makes part readable: a path stays a path; oa-loan:<N> is received,
// and its region is named to sd.cpp under part. It answers false, with the
// reason in *why, when a loan cannot be read.
inline bool open_part(const std::string& part, Region* region, std::string* why) {
    *region = {};
    if (!loan_detail::named(part)) return true;
    std::int64_t h = 0;
    if (!loan_detail::handle(part, &h)) {
        *why = "the part argument is not oa-loan:<handle>";
        return false;
    }
    std::lock_guard<std::mutex> lock(loan_detail::mu());
    auto [it, fresh] = loan_detail::loans().try_emplace(h);
    loan_detail::Entry* e = &it->second;
    if (fresh) {
        const void* data = nullptr;
        std::uint64_t size = 0;
        const char* refused = nullptr;
        if (sd_oa_receive_loan(h, &data, &size, &refused) != 0) {
            e->refusal = std::string("the loan was refused: ") + (refused ? refused : "refused");
        } else if (size > SIZE_MAX) {
            e->refusal = "the lent part is larger than this process can address";
        } else {
            e->region = {static_cast<const unsigned char*>(data), size};
            sd_set_memory_file(part.c_str(), data, static_cast<std::size_t>(size));
        }
    }
    if (!e->refusal.empty()) {
        *why = e->refusal;
        return false;
    }
    *region = e->region;
    return true;
}

// What the text_encoder part feeds: sd.cpp's llm_path (Qwen, Gemma, Mistral
// encoders) or its t5xxl_path (T5 and UMT5 encoders).
enum class TextEncoder { Llm, T5 };

// A part's bytes, opened for reading from the start.
class PartFile {
public:
    explicit PartFile(const std::string& part) {
        std::string why;
        if (!open_part(part, &region_, &why)) return;
        if (!region_.data) f_ = std::fopen(part.c_str(), "rb");
    }
    ~PartFile() {
        if (f_) std::fclose(f_);
    }
    PartFile(const PartFile&) = delete;
    PartFile& operator=(const PartFile&) = delete;
    bool ok() const { return f_ != nullptr || region_.data != nullptr; }
    bool read(void* into, std::size_t n) {
        if (region_.data) {
            if (n > region_.size - at_) return false;
            std::memcpy(into, region_.data + at_, n);
            at_ += n;
            return true;
        }
        return f_ && std::fread(into, 1, n, f_) == n;
    }
    bool skip(std::uint64_t n) {
        if (region_.data) {
            if (n > region_.size - at_) return false;
            at_ += n;
            return true;
        }
        if (!f_ || n > static_cast<std::uint64_t>(INT64_MAX)) return false;
#ifdef _WIN32
        return _fseeki64(f_, static_cast<std::int64_t>(n), SEEK_CUR) == 0;
#else
        return fseeko(f_, static_cast<off_t>(n), SEEK_CUR) == 0;
#endif
    }

private:
    std::FILE* f_ = nullptr;
    Region region_;
    std::uint64_t at_ = 0;
};

namespace parts_detail {
template <class T>
bool scalar(PartFile& f, T& v) { return f.read(&v, sizeof v); }

inline bool string(PartFile& f, std::string& s, std::uint64_t limit) {
    std::uint64_t n = 0;
    if (!scalar(f, n) || n > limit) return false;
    s.resize(static_cast<std::size_t>(n));
    return n == 0 || f.read(&s[0], s.size());
}

// GGUF value type sizes for the fixed-width types; 0 for string and array.
inline std::uint64_t width(std::uint32_t type) {
    switch (type) {
        case 0: case 1: case 7: return 1;
        case 2: case 3: return 2;
        case 4: case 5: case 6: return 4;
        case 10: case 11: case 12: return 8;
    }
    return 0;
}

inline bool skip_value(PartFile& f, std::uint32_t type) {
    if (type == 8) {
        std::uint64_t n = 0;
        return scalar(f, n) && f.skip(n);
    }
    if (type == 9) {
        std::uint32_t inner = 0;
        std::uint64_t count = 0;
        if (!scalar(f, inner) || !scalar(f, count)) return false;
        if (inner == 8) {
            for (std::uint64_t i = 0; i < count; ++i)
                if (!skip_value(f, 8)) return false;
            return true;
        }
        const std::uint64_t w = width(inner);
        return w != 0 && count <= UINT64_MAX / w && f.skip(count * w);
    }
    const std::uint64_t w = width(type);
    return w != 0 && f.skip(w);
}

// general.architecture of a GGUF file, or empty.
inline std::string gguf_architecture(PartFile& f) {
    std::uint32_t version = 0;
    std::uint64_t tensors = 0, keys = 0;
    if (!scalar(f, version) || !scalar(f, tensors) || !scalar(f, keys)) return {};
    for (std::uint64_t i = 0; i < keys; ++i) {
        std::string key;
        std::uint32_t type = 0;
        if (!string(f, key, 65536) || !scalar(f, type)) return {};
        if (key == "general.architecture" && type == 8) {
            std::string arch;
            return string(f, arch, 256) ? arch : std::string();
        }
        if (!skip_value(f, type)) return {};
    }
    return {};
}
}  // namespace parts_detail

// The encoder kind of the text_encoder part, read from the bytes' own header:
// a GGUF file by its general.architecture, a safetensors file by its tensor
// names (T5's encoder.block.N). Anything else reads as an LLM encoder, the
// kind of every image set OA ships.
inline TextEncoder text_encoder_kind(const std::string& part) {
    PartFile f(part);
    char magic[4] = {};
    if (!f.read(magic, 4)) return TextEncoder::Llm;
    if (std::string(magic, 4) == "GGUF") {
        const std::string arch = parts_detail::gguf_architecture(f);
        return arch.find("t5") != std::string::npos ? TextEncoder::T5 : TextEncoder::Llm;
    }
    // safetensors: an 8-byte little-endian header length, then a JSON header.
    PartFile g(part);
    std::string header;
    if (!parts_detail::string(g, header, 100u << 20)) return TextEncoder::Llm;
    return header.find("\"encoder.block.") != std::string::npos ? TextEncoder::T5 : TextEncoder::Llm;
}

}  // namespace sd_oa

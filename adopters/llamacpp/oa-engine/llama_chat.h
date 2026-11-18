// llama_chat: the chat generation OA's llama.cpp engine programs share:
// UTF-8 boundaries, prefix reuse on one sequence and the sampler.
// llama-oa-engine (chat@3 over OA IPC) and llama-chat-engine (chat-engine@1
// on OA's engine SDK) both run their turns through it.
#pragma once

#include "common.h"
#include "llama.h"

#include <algorithm>
#include <cstdint>
#include <memory>
#include <random>
#include <string>
#include <vector>

namespace oa_engine {

// utf8_boundary is the largest m <= n at which s[0:m] ends on a whole UTF-8
// character, so a text append never splits one.
inline std::size_t utf8_boundary(const std::string& s, std::size_t n) {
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
inline std::string valid_utf8(const std::string& s) {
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

enum class Eval { Done, Stopped, Failed };

// Sequence is the one chat sequence of a context and the tokens its KV cache
// holds.
struct Sequence {
    llama_context* ctx = nullptr;
    std::size_t batch = 2048;
    std::vector<llama_token> cached;

    // evaluate brings the sequence to tokens, reusing the prefix the KV
    // cache already holds. With logits it leaves the last token's logits to
    // sample from. stop is asked between batches.
    template <class Stop>
    Eval evaluate(const std::vector<llama_token>& tokens, bool logits, std::size_t& reused, Stop stop) {
        std::size_t n = 0;
        while (n < cached.size() && n < tokens.size() && cached[n] == tokens[n]) ++n;
        if (logits && n == tokens.size() && n > 0) --n;
        llama_memory_t memory = llama_get_memory(ctx);
        if (!llama_memory_seq_rm(memory, 0, static_cast<llama_pos>(n), -1)) {
            llama_memory_clear(memory, true);
            n = 0;
        }
        cached.resize(n);
        reused = n;
        for (std::size_t at = n; at < tokens.size(); at += batch) {
            if (stop()) return Eval::Stopped;
            const auto count = std::min(batch, tokens.size() - at);
            if (llama_decode(ctx, llama_batch_get_one(const_cast<llama_token*>(tokens.data() + at), static_cast<std::int32_t>(count))) != 0) {
                clear();
                return Eval::Failed;
            }
            cached.insert(cached.end(), tokens.begin() + static_cast<std::ptrdiff_t>(at), tokens.begin() + static_cast<std::ptrdiff_t>(at + count));
        }
        return Eval::Done;
    }

    // accept decodes one sampled token onto the sequence.
    bool accept(llama_token token) {
        if (llama_decode(ctx, llama_batch_get_one(&token, 1)) != 0) {
            clear();
            return false;
        }
        cached.push_back(token);
        return true;
    }

    void clear() {
        llama_memory_clear(llama_get_memory(ctx), true);
        cached.clear();
    }
};

using Sampler = std::unique_ptr<llama_sampler, decltype(&llama_sampler_free)>;

// sampler is greedy at temperature zero, and otherwise top-k 40, top-p
// 0.95, min-p 0.05 and temperature, seeded from seed when it is set.
inline Sampler sampler(double temperature, const std::int64_t* seed = nullptr) {
    Sampler s(llama_sampler_chain_init(llama_sampler_chain_default_params()), &llama_sampler_free);
    if (temperature <= 0) {
        llama_sampler_chain_add(s.get(), llama_sampler_init_greedy());
        return s;
    }
    llama_sampler_chain_add(s.get(), llama_sampler_init_top_k(40));
    llama_sampler_chain_add(s.get(), llama_sampler_init_top_p(0.95f, 1));
    llama_sampler_chain_add(s.get(), llama_sampler_init_min_p(0.05f, 1));
    llama_sampler_chain_add(s.get(), llama_sampler_init_temp(static_cast<float>(temperature)));
    llama_sampler_chain_add(s.get(), llama_sampler_init_dist(seed ? static_cast<std::uint32_t>(*seed) : std::random_device{}()));
    return s;
}

// held is how many trailing bytes of pending could still begin one of stops.
inline std::size_t held(const std::string& pending, const std::vector<std::string>& stops) {
    std::size_t hold = 0;
    for (const auto& s : stops)
        for (std::size_t len = std::min(s.size() ? s.size() - 1 : 0, pending.size()); len > hold; --len)
            if (pending.compare(pending.size() - len, len, s, 0, len) == 0) {
                hold = len;
                break;
            }
    return hold;
}

}  // namespace oa_engine

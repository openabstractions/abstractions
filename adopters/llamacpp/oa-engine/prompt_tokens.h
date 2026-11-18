// prompt_tokens: the tokens of a rendered chat prompt, as llama-oa-engine
// evaluates them. Template text parses special tokens, which is how the
// template writes its turn markers. Text from messages, which the template
// marks as input, is tokenized as plain text, so a message that contains a
// marker such as <|im_start|> cannot start a turn of its own. Only the first
// part adds the vocabulary's BOS token.
#pragma once

#include "chat.h"
#include "common.h"
#include "llama.h"

#include <vector>

namespace oa_engine {

inline std::vector<llama_token> prompt_tokens(const llama_vocab* vocab, const common_chat_prompt& prompt) {
    std::vector<llama_token> out;
    bool first = true;
    for (const auto& part : prompt.parts) {
        const auto tokens = common_tokenize(vocab, part.text, first, !part.is_input());
        out.insert(out.end(), tokens.begin(), tokens.end());
        first = false;
    }
    return out;
}

} // namespace oa_engine

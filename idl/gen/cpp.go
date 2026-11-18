package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const cppEscMinimal = `
inline void esc(std::string& out, const std::string& s) {
    out += '"';
    for (unsigned char c : s) esc_byte(out, c);
    out += '"';
}
`

const cppEscASCII = `
inline void unit(std::string& out, std::uint32_t u) {
    static const char* kHex = "0123456789abcdef";
    out += "\\u";
    out += kHex[(u >> 12) & 0xF];
    out += kHex[(u >> 8) & 0xF];
    out += kHex[(u >> 4) & 0xF];
    out += kHex[u & 0xF];
}

inline void esc(std::string& out, const std::string& s) {
    out += '"';
    for (std::size_t i = 0; i < s.size();) {
        const unsigned char c = static_cast<unsigned char>(s[i]);
        if (c < 0x80) {
            esc_byte(out, c);
            ++i;
            continue;
        }
        std::uint32_t cp = 0;
        std::size_t n = 0;
        if (c >= 0xF0) {
            cp = (c & 0x07u) << 18 | (s[i + 1] & 0x3Fu) << 12 | (s[i + 2] & 0x3Fu) << 6 | (s[i + 3] & 0x3Fu);
            n = 4;
        } else if (c >= 0xE0) {
            cp = (c & 0x0Fu) << 12 | (s[i + 1] & 0x3Fu) << 6 | (s[i + 2] & 0x3Fu);
            n = 3;
        } else {
            cp = (c & 0x1Fu) << 6 | (s[i + 1] & 0x3Fu);
            n = 2;
        }
        if (cp > 0xFFFF) {
            cp -= 0x10000;
            unit(out, 0xD800 + (cp >> 10));
            unit(out, 0xDC00 + (cp & 0x3FF));
        } else {
            unit(out, cp);
        }
        i += n;
    }
    out += '"';
}
`

// cppHeader opens the definition's namespace with the two names every caller
// meets: the opaque payload and the refusal a codec throws.
const cppHeader = `#pragma once

#include <cstddef>
#include <cstdint>
#include <map>
#include <optional>
#include <stdexcept>
#include <string>
#include <string_view>
#include <vector>

namespace rec {

using Raw = std::string;

` + cppRefusal + `
`

const cppCommon = `
inline void esc(std::string& out, const std::string& s);

inline void esc_byte(std::string& out, unsigned char c) {
    static const char* kHex = "0123456789abcdef";
    switch (c) {
        case '"': out += "\\\""; return;
        case '\\': out += "\\\\"; return;
        case 0x08: out += "\\b"; return;
        case 0x0c: out += "\\f"; return;
        case '\n': out += "\\n"; return;
        case '\r': out += "\\r"; return;
        case '\t': out += "\\t"; return;
        default: break;
    }
    if (c < 0x20) {
        out += "\\u00";
        out += kHex[c >> 4];
        out += kHex[c & 0x0F];
    } else {
        out += static_cast<char>(c);
    }
}

inline void num(std::string& out, std::int64_t n) { out += std::to_string(n); }

inline void pad(std::string& out, int depth) {
    out.append(static_cast<std::size_t>(depth) * @INDENT@, ' ');
}

inline void strs(std::string& out, const std::vector<std::string>& v, int depth) {
    if (v.empty()) { out += "[]"; return; }
    out += "[\n";
    for (std::size_t i = 0; i < v.size(); ++i) {
        pad(out, depth + 1);
        esc(out, v[i]);
        if (i + 1 < v.size()) out += ',';
        out += '\n';
    }
    pad(out, depth);
    out += ']';
}

@ENUM_LIST_HELPER@

inline bool ws(unsigned char c) { return c == ' ' || c == '\t' || c == '\n' || c == '\r'; }

// raw writes an opaque value's bytes as they are ([DEF-A3]).
inline void raw(std::string& out, const std::string& s, int /*depth*/) {
    // Whitespace around the value is not part of it.
    std::size_t i = 0, j = s.size();
    while (i < j && ws(static_cast<unsigned char>(s[i]))) ++i;
    while (j > i && ws(static_cast<unsigned char>(s[j - 1]))) --j;
    out.append(s, i, j - i);
}

// std::char_traits<char>::compare is specified to order by unsigned char, so a
// std::map<std::string, ...> already walks its keys in UTF-8 byte order — which
// is what the definition declares. Nothing sorts here because nothing needs to.
inline void rawmap(std::string& out, const std::map<std::string, Raw>& m, int depth) {
    if (m.empty()) { out += "{}"; return; }
    out += "{\n";
    std::size_t i = 0;
    for (const auto& kv : m) {
        pad(out, depth + 1);
        esc(out, kv.first);
        out += ": ";
        raw(out, kv.second, depth + 1);
        if (++i < m.size()) out += ',';
        out += '\n';
    }
    pad(out, depth);
    out += '}';
}
`

const cppEnumListHelper = `template <typename E>
inline void enum_strs(std::string& out, const std::vector<E>& v, int depth) {
    if (v.empty()) { out += "[]"; return; }
    out += "[\n";
    for (std::size_t i = 0; i < v.size(); ++i) {
        pad(out, depth + 1);
        esc(out, std::string(wire_name(v[i])));
        if (i + 1 < v.size()) out += ',';
        out += '\n';
    }
    pad(out, depth);
    out += ']';
}
`

const cppStrMap = `
inline void strmap(std::string& out, const std::map<std::string, std::string>& m, int depth) {
    if (m.empty()) { out += "{}"; return; }
    out += "{\n";
    std::size_t i = 0;
    for (const auto& kv : m) {
        pad(out, depth + 1);
        esc(out, kv.first);
        out += ": ";
        esc(out, kv.second);
        if (++i < m.size()) out += ',';
        out += '\n';
    }
    pad(out, depth);
    out += '}';
}
`

const cppEncList = `
template <typename T>
inline void enc_list(std::string& out, const std::vector<T>& v, int depth,
                     void (*enc)(std::string&, const T&, int)) {
    if (v.empty()) { out += "[]"; return; }
    out += "[\n";
    for (std::size_t i = 0; i < v.size(); ++i) {
        pad(out, depth + 1);
        enc(out, v[i], depth + 1);
        if (i + 1 < v.size()) out += ',';
        out += '\n';
    }
    pad(out, depth);
    out += ']';
}
`

const cppRefusal = `class Refusal : public std::runtime_error {
public:
    Refusal(const char* word, std::size_t offset)
        : std::runtime_error(std::string("refused: ") + word + " at byte " + std::to_string(offset)),
          word(word),
          offset(offset) {}
    const char* word;
    std::size_t offset;
};`

const cppDecodeCommon = `
inline constexpr int kDepthLimit = @DEPTH@;
inline constexpr std::size_t kI64Digits = 19;

inline void append_rune(std::string& out, std::uint32_t cp) {
    if (cp < 0x80) {
        out += static_cast<char>(cp);
    } else if (cp < 0x800) {
        out += static_cast<char>(0xC0 | (cp >> 6));
        out += static_cast<char>(0x80 | (cp & 0x3F));
    } else if (cp < 0x10000) {
        out += static_cast<char>(0xE0 | (cp >> 12));
        out += static_cast<char>(0x80 | ((cp >> 6) & 0x3F));
        out += static_cast<char>(0x80 | (cp & 0x3F));
    } else {
        out += static_cast<char>(0xF0 | (cp >> 18));
        out += static_cast<char>(0x80 | ((cp >> 12) & 0x3F));
        out += static_cast<char>(0x80 | ((cp >> 6) & 0x3F));
        out += static_cast<char>(0x80 | (cp & 0x3F));
    }
}

inline bool valid_utf8(const std::string& b) {
    for (std::size_t i = 0; i < b.size();) {
        const unsigned char c = static_cast<unsigned char>(b[i]);
        if (c < 0x80) { ++i; continue; }
        std::size_t n = 0;
        std::uint32_t cp = 0;
        if ((c >> 5) == 0x6) { n = 2; cp = c & 0x1Fu; }
        else if ((c >> 4) == 0xE) { n = 3; cp = c & 0x0Fu; }
        else if ((c >> 3) == 0x1E) { n = 4; cp = c & 0x07u; }
        else return false;
        if (i + n > b.size()) return false;
        for (std::size_t k = 1; k < n; ++k) {
            const unsigned char t = static_cast<unsigned char>(b[i + k]);
            if ((t >> 6) != 0x2) return false;
            cp = cp << 6 | (t & 0x3Fu);
        }
        static const std::uint32_t kLowest[5] = {0, 0, 0x80, 0x800, 0x10000};
        if (cp < kLowest[n] || cp > 0x10FFFF || (cp >= 0xD800 && cp <= 0xDFFF)) return false;
        i += n;
    }
    return true;
}

struct Reader {
    std::string_view buf;
    std::size_t pos = 0;
    int depth = 0;
    int limit = 0;
    int ceiling = 0;
    // The max_encoded a check proved for the value ending before proven_end.
    mutable std::size_t proven = 0, proven_end = 0;
    int depth_limit() const {int own=ceiling>0?ceiling:kDepthLimit;return limit>0&&limit<own?limit:own;}

    [[noreturn]] void refuse(const char* word) const { throw Refusal(word, pos); }

    unsigned char at() const {
        return pos < buf.size() ? static_cast<unsigned char>(buf[pos]) : 0;
    }

    bool digit() const { return at() >= '0' && at() <= '9'; }

    void skip_ws() {
        while (pos < buf.size() && ws(static_cast<unsigned char>(buf[pos]))) ++pos;
    }

    void enter() {
        if (++depth > depth_limit()) refuse("depth_exceeded");
    }

    std::string str() {
        if (at() != '"') refuse("wrong_type");
        ++pos;
        std::string out;
        for (;;) {
            if (pos >= buf.size()) refuse("malformed");
            const unsigned char c = static_cast<unsigned char>(buf[pos]);
            if (c == '"') {
                ++pos;
                if (!valid_utf8(out)) refuse("bad_string");
                return out;
            }
            if (c < 0x20) refuse("bad_string");
            if (c == '\\') {
                escape(out);
            } else {
                out += static_cast<char>(c);
                ++pos;
            }
        }
    }

    void escape(std::string& out) {
        ++pos;
        if (pos >= buf.size()) refuse("malformed");
        const unsigned char c = static_cast<unsigned char>(buf[pos]);
        ++pos;
        switch (c) {
            case '"': case '\\': case '/': out += static_cast<char>(c); return;
            case 'b': out += static_cast<char>(0x08); return;
            case 'f': out += static_cast<char>(0x0c); return;
            case 'n': out += '\n'; return;
            case 'r': out += '\r'; return;
            case 't': out += '\t'; return;
            case 'u': break;
            default: refuse("bad_string");
        }
        std::uint32_t u = hex4();
        if (u >= 0xDC00 && u <= 0xDFFF) refuse("bad_string");
        if (u >= 0xD800 && u <= 0xDBFF) {
            if (pos + 1 >= buf.size() || buf[pos] != '\\' || buf[pos + 1] != 'u') refuse("bad_string");
            pos += 2;
            const std::uint32_t low = hex4();
            if (low < 0xDC00 || low > 0xDFFF) refuse("bad_string");
            u = 0x10000 + ((u - 0xD800) << 10) + (low - 0xDC00);
        }
        append_rune(out, u);
    }

    std::uint32_t hex4() {
        if (pos + 4 > buf.size()) refuse("bad_string");
        std::uint32_t u = 0;
        for (std::size_t i = 0; i < 4; ++i) {
            const unsigned char c = static_cast<unsigned char>(buf[pos + i]);
            if (c >= '0' && c <= '9') u = u << 4 | static_cast<std::uint32_t>(c - '0');
            else if (c >= 'a' && c <= 'f') u = u << 4 | static_cast<std::uint32_t>(c - 'a' + 10);
            else if (c >= 'A' && c <= 'F') u = u << 4 | static_cast<std::uint32_t>(c - 'A' + 10);
            else refuse("bad_string");
        }
        pos += 4;
        return u;
    }

    std::int64_t integer(std::int64_t low, std::int64_t high) {
        const unsigned char c = at();
        if (c != '-' && !digit()) refuse("wrong_type");
        const bool negative = c == '-';
        if (negative) ++pos;
        if (!digit()) refuse("malformed");
        std::uint64_t u = 0;
        if (at() == '0') {
            ++pos;
        } else {
            while (digit()) {
                if (u > 922337203685477580ULL) refuse("number_spelling");
                u = u * 10 + static_cast<std::uint64_t>(at() - '0');
                ++pos;
            }
        }
        const unsigned char after = at();
        if (after == '.' || after == 'e' || after == 'E' || digit()) refuse("number_spelling");
        if (negative && u == 0) refuse("number_spelling");
        std::int64_t n = 0;
        if (negative) {
            if (u > (1ULL << 63)) refuse("number_spelling");
            n = u == (1ULL << 63) ? INT64_MIN : -static_cast<std::int64_t>(u);
        } else {
            if (u > static_cast<std::uint64_t>(INT64_MAX)) refuse("number_spelling");
            n = static_cast<std::int64_t>(u);
        }
        if (n < low || n > high) refuse("number_spelling");
        return n;
    }

    bool boolean() {
        if (at() == 't') { literal("true"); return true; }
        if (at() == 'f') { literal("false"); return false; }
        refuse("wrong_type");
    }

    void literal(std::string_view word) {
        if (buf.substr(pos, word.size()) != word) refuse("malformed");
        pos += word.size();
    }

    std::vector<std::string> str_list() {
        if (at() != '[') refuse("wrong_type");
        enter();
        ++pos;
        std::vector<std::string> out;
        skip_ws();
        if (at() != ']') {
            for (;;) {
                skip_ws();
                out.push_back(str());
                skip_ws();
                if (at() != ',') break;
                ++pos;
            }
        }
        if (at() != ']') refuse("malformed");
        ++pos;
        --depth;
        return out;
    }

    std::map<std::string, Raw> raw_map() {
        if (at() != '{') refuse("wrong_type");
        enter();
        ++pos;
        std::map<std::string, Raw> out;
        skip_ws();
        if (at() != '}') {
            for (;;) {
                skip_ws();
                if (at() != '"') refuse("malformed");
                const std::string k = str();
@DUPKEY@                skip_ws();
                if (at() != ':') refuse("malformed");
                ++pos;
                skip_ws();
                out[k] = raw_value();
                skip_ws();
                if (at() != ',') break;
                ++pos;
            }
        }
        if (at() != '}') refuse("malformed");
        ++pos;
        --depth;
        return out;
    }

    Raw raw_value() {
        const std::size_t start = pos;
        skip_value();
        return std::string(buf.substr(start, pos - start));
    }

    void skip_value() {
        const unsigned char c = at();
        if (c == '"') skip_string();
        else if (c == '{' || c == '[') skip_container();
        else if (c == 't') literal("true");
        else if (c == 'f') literal("false");
        else if (c == 'n') literal("null");
        else if (c == '-' || digit()) skip_number();
        else refuse("malformed");
    }

    // An opaque value is validated and carried, never interpreted. Its syntax is
    // the record's own — the same string reader, so an escape, a control byte or
    // a lone surrogate is judged identically at any depth — and what it is free
    // to spell, it keeps: the bytes between these two offsets are what a writer
    // re-emits. A number is walked, never converted, so a value no host type
    // holds survives the reader that carried it.
    void skip_string() { str(); }

    void some_digits() {
        int n = 0;
        while (digit()) { ++pos; ++n; }
        if (n == 0) refuse("number_spelling");
    }

    void skip_number() {
        if (at() == '-') ++pos;
        const unsigned char c = at();
        if (c == '0') ++pos;
        else if (c >= '1' && c <= '9') { while (digit()) ++pos; }
        else refuse("number_spelling");
        if (at() == '.') { ++pos; some_digits(); }
        if (at() == 'e' || at() == 'E') {
            ++pos;
            if (at() == '+' || at() == '-') ++pos;
            some_digits();
        }
    }

    void skip_container() {
        const unsigned char opener = at();
        const char shut = opener == '{' ? '}' : ']';
        enter();
        ++pos;
        skip_ws();
@SKIPSEEN@        if (at() != static_cast<unsigned char>(shut)) {
            for (;;) {
                skip_ws();
                if (opener == '{') {
                    if (at() != '"') refuse("malformed");
                    @SKIPKEY@str();
@SKIPDUP@                    skip_ws();
                    if (at() != ':') refuse("malformed");
                    ++pos;
                    skip_ws();
                }
                skip_value();
                skip_ws();
                if (at() != ',') break;
                ++pos;
            }
        }
        if (at() != static_cast<unsigned char>(shut)) refuse("malformed");
        ++pos;
        --depth;
    }
};
`

const cppStrMapDecode = `
inline std::map<std::string, std::string> str_map(Reader& r) {
    if (r.at() != '{') r.refuse("wrong_type");
    r.enter();
    ++r.pos;
    std::map<std::string, std::string> out;
    r.skip_ws();
    if (r.at() != '}') {
        for (;;) {
            r.skip_ws();
            if (r.at() != '"') r.refuse("malformed");
            const std::string k = r.str();
@STRDUP@            r.skip_ws();
            if (r.at() != ':') r.refuse("malformed");
            ++r.pos;
            r.skip_ws();
            out[k] = r.str();
            r.skip_ws();
            if (r.at() != ',') break;
            ++r.pos;
        }
    }
    if (r.at() != '}') r.refuse("malformed");
    ++r.pos;
    --r.depth;
    return out;
}
`

const cppDecodeList = `
template <typename T>
inline std::vector<T> decode_list(Reader& r, T (*elem)(Reader&)) {
    if (r.at() != '[') r.refuse("wrong_type");
    r.enter();
    ++r.pos;
    std::vector<T> out;
    r.skip_ws();
    if (r.at() != ']') {
        for (;;) {
            r.skip_ws();
            out.push_back(elem(r));
            r.skip_ws();
            if (r.at() != ',') break;
            ++r.pos;
        }
    }
    if (r.at() != ']') r.refuse("malformed");
    ++r.pos;
    --r.depth;
    return out;
}
`

const cppDupKeyRefuse = `                if (out.count(k) != 0) refuse("duplicate_key");
`

const cppStrDupKey = `            if (out.count(k) != 0) r.refuse("duplicate_key");
`

const cppSkipDupKey = `                    if (!seen.emplace(k, true).second) refuse("duplicate_key");
`

const cppTimestamp = `
inline bool digits(std::string_view s, std::size_t i, std::size_t n) {
    if (s.size() < i + n) return false;
    for (std::size_t k = 0; k < n; ++k) {
        if (s[i + k] < '0' || s[i + k] > '9') return false;
    }
    return true;
}

inline bool date_part(std::string_view s) {
    return s.size() >= 19 && digits(s, 0, 4) && s[4] == '-' && digits(s, 5, 2) && s[7] == '-' &&
           digits(s, 8, 2) && digits(s, 11, 2) && s[13] == ':' && digits(s, 14, 2) && s[16] == ':' &&
           digits(s, 17, 2);
}

// [DEF-G1] rfc3339-wide: what a reader accepts. Any fraction of one to nine
// digits or none, either case of the separators, and a numeric offset.
inline bool lexical_timestamp(std::string_view s) {
    if (!date_part(s) || (s[10] != 'T' && s[10] != 't')) return false;
    std::size_t i = 19;
    if (i < s.size() && s[i] == '.') {
        ++i;
        const std::size_t start = i;
        while (i < s.size() && s[i] >= '0' && s[i] <= '9') ++i;
        if (i - start < 1 || i - start > 9) return false;
    }
    if (i >= s.size()) return false;
    if (s[i] == 'Z' || s[i] == 'z') return i + 1 == s.size();
    if (s[i] != '+' && s[i] != '-') return false;
    return s.size() == i + 6 && digits(s, i + 1, 2) && s[i + 3] == ':' && digits(s, i + 4, 2);
}

// [DEF-G2] rfc3339-micros: what a writer emits. Exactly six fractional digits,
// upper-case separators, UTC.
inline bool micros_timestamp(std::string_view s) {
    return s.size() == 27 && normalized_timestamp(s) == s;
}

inline std::string read_timestamp(Reader& r) {
    const std::size_t at = r.pos;
    const std::string s = r.str();
    if (!wide_timestamp(s)) {
        r.pos = at;
        r.refuse("bad_timestamp");
    }
    return s;
}
`

func cppDecoder(b *strings.Builder, s *Definition) {
	emitMaxEncodedReader(b, s, "cpp")
	if len(s.Services) > 0 && s.Vocab != nil {
		fmt.Fprintf(b, "inline void derive(const Reader&, %s&);\n", s.Document)
	}
	b.WriteString("\n")
	for _, st := range s.Structs {
		fmt.Fprintf(b, "inline %s decode_%s(Reader& r);\n", st.Name, cppFn(st.Name))
	}
	for _, st := range s.Structs {
		cppStructDecoder(b, s, st)
	}
	cppDerive(b, s)
}

func cppStructDecoder(b *strings.Builder, s *Definition, st Struct) {
	fmt.Fprintf(b, "\ninline %s decode_%s(Reader& r) {\n", st.Name, cppFn(st.Name))
	if st.CodecDepthLimit > 0 {
		fmt.Fprintf(b, "const int previous_ceiling=r.ceiling;struct LimitRestore{Reader&r;int previous;~LimitRestore(){r.ceiling=previous;}} restore{r,previous_ceiling};r.ceiling=%d;\n", st.CodecDepthLimit)
	}
	b.WriteString("    if (r.at() != '{') r.refuse(\"wrong_type\");\n")
	emitMaxEncodedDecode(b, st, "cpp")
	b.WriteString("    r.enter();\n    ++r.pos;\n")
	fmt.Fprintf(b, "    %s v;\n", st.Name)
	if tracksSkippedKeys(s, st) {
		b.WriteString("    std::map<std::string, bool> unknown_keys;\n")
	}
	for _, f := range st.Fields {
		if cppClosedEnum(f) {
			fmt.Fprintf(b, "    std::optional<std::string> %s;\n", cppWireLocal(f))
		} else if cppClosedEnumList(f) {
			fmt.Fprintf(b, "    std::optional<std::vector<std::string>> %s;\n", cppWireLocal(f))
		}
	}
	if len(st.Fields) > 0 {
		b.WriteString("    std::uint32_t seen = 0;\n")
	}
	b.WriteString("    r.skip_ws();\n")
	b.WriteString("    if (r.at() != '}') {\n        for (;;) {\n            r.skip_ws();\n")
	b.WriteString("            if (r.at() != '\"') r.refuse(\"malformed\");\n            const std::string key = r.str();\n")
	b.WriteString("            r.skip_ws();\n            if (r.at() != ':') r.refuse(\"malformed\");\n            ++r.pos;\n            r.skip_ws();\n")
	for i, f := range st.Fields {
		kw := "} else if"
		if i == 0 {
			kw = "            if"
		}
		fmt.Fprintf(b, "%s (key == %q) {\n", kw, f.Name)
		fmt.Fprintf(b, "                if (seen & %du) r.refuse(\"duplicate_field\");\n", 1<<i)
		fmt.Fprintf(b, "                seen |= %du;\n", 1<<i)
		if cppClosedEnum(f) {
			fmt.Fprintf(b, "                %s = r.str();\n            ", cppWireLocal(f))
		} else if cppClosedEnumList(f) {
			fmt.Fprintf(b, "                %s = r.str_list();\n            ", cppWireLocal(f))
		} else {
			fmt.Fprintf(b, "                v.%s = %s;\n            ", f.Ident("cpp"), cppRead(s, f))
		}
	}
	if len(st.Fields) == 0 {
		b.WriteString("            if (false) {\n            ")
	}
	b.WriteString("} else {\n")
	if st.RefuseUnknown() {
		b.WriteString("                r.refuse(\"unknown_field\");\n")
	} else if st.PreservesUnknown() {
		if s.Encoding.RefuseDuplicateKeys() {
			b.WriteString("                if (v.extras.find(key) != v.extras.end()) r.refuse(\"duplicate_key\");\n")
		}
		b.WriteString("                v.extras[key] = r.raw_value();\n")
	} else {
		if tracksSkippedKeys(s, st) {
			b.WriteString("                if (!unknown_keys.emplace(key, true).second) r.refuse(\"duplicate_key\");\n")
		}
		b.WriteString("                r.skip_value();\n")
	}
	b.WriteString("            }\n            r.skip_ws();\n            if (r.at() != ',') break;\n            ++r.pos;\n        }\n    }\n")
	b.WriteString("    if (r.at() != '}') r.refuse(\"malformed\");\n    ++r.pos;\n    --r.depth;\n")
	if req := requiredMask(st); req != 0 {
		fmt.Fprintf(b, "    if ((seen & %du) != %du) r.refuse(\"missing_field\");\n", req, req)
	}
	emitEqualities(b, st, "cpp", false)
	for _, f := range st.Fields {
		if cppClosedEnumList(f) {
			fmt.Fprintf(b, "    if (%[1]s) {\n        v.%[2]s.reserve(%[1]s->size());\n        for (const auto& name : *%[1]s) { const auto parsed = %[3]s(name); if (!parsed) r.refuse(\"bad_enum\"); v.%[2]s.push_back(*parsed); }\n    }\n", cppWireLocal(f), f.Ident("cpp"), cppParseName(f.EnumType))
			continue
		}
		if !cppClosedEnum(f) {
			continue
		}
		fmt.Fprintf(b, "    if (%s) {\n        const auto parsed = %s(*%s);\n        if (!parsed) r.refuse(\"bad_enum\");\n        v.%s = *parsed;\n    }\n",
			cppWireLocal(f), cppParseName(f.EnumType), cppWireLocal(f), f.Ident("cpp"))
	}
	if len(s.Services) > 0 && st.Name == s.Document && s.Vocab != nil {
		b.WriteString("    derive(r, v);\n")
	}
	configValueDecodeCheck(b, s, st, "cpp")
	b.WriteString("    return v;\n}\n")
}

func cppRead(s *Definition, f Field) string {
	switch f.Type {
	case "binary":
		return "decode_binary(r.str())"
	case "string":
		if f.Grammar.Named() {
			return "read_timestamp(r)"
		}
		return "r.str()"
	case "i32":
		return "static_cast<std::int32_t>(r.integer(INT32_MIN, INT32_MAX))"
	case "i64":
		return "r.integer(INT64_MIN, INT64_MAX)"
	case "bool":
		return "r.boolean()"
	case "json":
		return "r.raw_value()"
	case "list<string>":
		return "r.str_list()"
	case "map<string,json>":
		return "r.raw_map()"
	case "list<json>":
		return "raw_list(r)"
	case "map<string,string>":
		return "str_map(r)"
	}
	if elem := s.Repeated(f.Type); elem != "" {
		return "decode_list<" + cppTypeName(s, elem) + ">(r, decode_" + cppFn(elem) + ")"
	}
	return "decode_" + cppFn(f.Type) + "(r)"
}

func cppDerive(b *strings.Builder, s *Definition) {
	v := s.Vocab
	if v == nil {
		return
	}
	fmt.Fprintf(b, "\ninline const std::vector<std::string> %s = {", cppConstant(v.Name, "terms"))
	for i, t := range v.Terms {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(b, "%q", t.Name)
	}
	b.WriteString("};\n")
	fmt.Fprintf(b, "inline const std::vector<std::string> %s = {", cppConstant(v.Name, "strip_critical"))
	first := true
	for _, t := range v.Terms {
		if !t.StripCritical {
			continue
		}
		if !first {
			b.WriteString(", ")
		}
		first = false
		fmt.Fprintf(b, "%q", t.Name)
	}
	b.WriteString("};\n")
	b.WriteString("\ninline bool holds(const std::vector<std::string>& v, const std::string& n) {\n")
	b.WriteString("    for (const auto& x : v) {\n        if (x == n) return true;\n    }\n    return false;\n}\n")
	if v.UsesMember() {
		b.WriteString(cppMember)
	}
	fmt.Fprintf(b, "\ninline void derive(const Reader& r, %s& v) {\n", v.Of)
	b.WriteString("    std::vector<std::string> kept;\n")
	fmt.Fprintf(b, "    for (const auto& name : v.%s) {\n", cppIdent(v.Critical))
	fmt.Fprintf(b, "        if (holds(%s, name)) continue;\n", cppConstant(v.Name, "strip_critical"))
	fmt.Fprintf(b, "        if (!holds(%s, name)) r.refuse(\"unknown_critical\");\n", cppConstant(v.Name, "terms"))
	fmt.Fprintf(b, "        if (!holds(v.%s, name)) r.refuse(\"not_a_subset\");\n", cppIdent(v.Names))
	b.WriteString("        kept.push_back(name);\n    }\n")
	fmt.Fprintf(b, "    v.%s = kept;\n", cppIdent(v.Critical))
	for _, t := range v.Terms {
		fmt.Fprintf(b, "    if ((%s) != holds(v.%s, %q)) r.refuse(\"content_mismatch\");\n", cppTest(s, t), cppIdent(v.Names), t.Name)
	}
	b.WriteString("}\n")
}

func cppTest(s *Definition, t Term) string {
	if t.Always() {
		return "true"
	}
	e := "v"
	for _, f := range t.Path {
		e += "." + f.Ident("cpp")
	}
	last := t.Last()
	switch {
	case t.Member != "":
		return fmt.Sprintf("member(%s, %q)", e, t.Member)
	case t.Membership():
		if cppClosedEnum(last) {
			if last.Omit == "absent" {
				e = "wire_name(" + e + ".value_or(" + cppEnumName(last.EnumType) + "{}))"
			} else {
				e = "wire_name(" + e + ")"
			}
		}
		parts := make([]string, len(t.Is))
		for i, w := range t.Is {
			parts[i] = fmt.Sprintf("%s == %q", e, w)
		}
		return strings.Join(parts, " || ")
	}
	return cppPresent(s, last, e)
}

const cppMember = `
// [DEF-A8] Whether an opaque value is an object naming this member with
// something other than null. The key is decoded, so two spellings of one name
// are one name; the value is neither decoded nor judged.
inline bool member(const Raw& raw, const std::string& name) {
    Reader r{raw};
    try {
        r.skip_ws();
        if (r.at() != '{') return false;
        ++r.pos;
        r.skip_ws();
        while (r.at() == '"') {
            const std::string k = r.str();
            r.skip_ws();
            ++r.pos;
            r.skip_ws();
            if (k == name) return r.at() != 'n';
            r.skip_value();
            r.skip_ws();
            if (r.at() != ',') return false;
            ++r.pos;
            r.skip_ws();
        }
    } catch (const Refusal&) {
        return false;
    }
    return false;
}
`

func genCpp(s *Definition) string {
	copy := *s
	copy.EndpointHashes = endpointDefinitionHashes(s)
	s = &copy
	s = enumCarriers(s)
	if s.NoIPC {
		return genInterfaceOnly(s, "cpp")
	}
	s = serviceTypes(s, usesIntrinsicEndpoint(s, "cpp"))
	var b strings.Builder
	header := cppHeader
	if hasCrashHook(s) {
		header = strings.Replace(header, "#include <vector>\n", "#include <vector>\n"+cppCrashHookIncludes, 1)
	}
	if len(s.Services) > 0 && hasReplies(s) {
		header = strings.Replace(header, "#include <cstddef>\n", "#include <atomic>\n#include <chrono>\n#include <cstddef>\n", 1)
		header = strings.Replace(header, "\nnamespace rec {\n", "\nnamespace abstraction { namespace ipc { namespace detail { struct GeneratedFrameCall; } } }\n\nnamespace rec {\n", 1)
	}
	if receiverIn(s) != nil {
		header = strings.Replace(header, "\nnamespace rec {\n", cHandleOps+"\nnamespace rec {\n", 1)
	}
	b.WriteString(header)
	b.WriteString(enumImportPrelude(s, "cpp"))
	cppVocabulary(&b, s)
	carriers := rsCarriers(s)
	for _, st := range cppStructOrder(s, carriers, false) {
		cppStruct(&b, s, st)
	}
	b.WriteString("\n// Codec machinery. Nothing here is API; it may change in any release.\nnamespace detail {\n")
	esc := cppEscMinimal
	if s.Encoding.EscapeNonASCII() {
		esc = cppEscASCII
	}
	enumListHelper := ""
	if hasEnumLists(s) {
		enumListHelper = cppEnumListHelper
	}
	prelude := strings.Replace(cppCommon, "@ENUM_LIST_HELPER@", enumListHelper, 1) + esc
	if s.PreservesUnknown() {
		prelude += "\ninline bool extra_fields(std::string&, const std::map<std::string, Raw>&, const std::vector<std::string>&, int, bool);\n"
	}
	if s.Timestamps() {
		prelude += "\ninline bool wide_timestamp(std::string_view);\ninline std::string normalized_timestamp(std::string_view);\ninline std::string write_timestamp(std::string_view);\n"
	}
	if s.StringMapDocument() {
		prelude += cppStrMap
	}
	if s.HasRepeated() {
		prelude += cppEncList
	}
	b.WriteString(strings.NewReplacer("@INDENT@", strconv.Itoa(s.Encoding.Indent)).Replace(opaqueLayout(s, "cpp", prelude)))
	if hasBinary(s) {
		b.WriteString("\ninline std::string encode_binary(const std::vector<std::uint8_t>&);\ninline std::vector<std::uint8_t> decode_binary(const std::string&);\n")
	}
	b.WriteString(recordImportPrelude(s, "cpp"))
	emitMaxEncodedWriter(&b, s, "cpp")
	for _, st := range cppStructOrder(s, carriers, true) {
		cppStruct(&b, s, st)
	}
	for _, st := range s.Structs {
		if !s.Envelope(st.Name) {
			fmt.Fprintf(&b, "inline void enc_%s(std::string&, const %s&, int);\n", cppFn(st.Name), st.Name)
		}
	}
	for _, st := range s.Structs {
		if !s.Envelope(st.Name) {
			cppEncoder(&b, s, st, false)
		}
	}
	dup, skipSeen, skipKey, skipDup, strDup := "", "", "", "", ""
	if s.Encoding.RefuseDuplicateKeys() {
		dup, skipSeen, skipKey, skipDup = cppDupKeyRefuse, "        std::map<std::string, bool> seen;\n", "const std::string k = ", cppSkipDupKey
		strDup = cppStrDupKey
	}
	decode := cppDecodeCommon
	if s.HasStringMap() {
		decode += cppStrMapDecode
	}
	if s.HasRepeated() {
		decode += cppDecodeList
	}
	b.WriteString(strings.NewReplacer(
		"@DEPTH@", strconv.Itoa(s.Encoding.DepthLimit),
		"@DUPKEY@", dup,
		"@SKIPSEEN@", skipSeen,
		"@SKIPKEY@", skipKey,
		"@SKIPDUP@", skipDup,
		"@STRDUP@", strDup,
	).Replace(decode))
	if s.Timestamps() {
		b.WriteString(cppTimestamp)
		b.WriteString(cppTimestampNormalize)
	}
	cppWireHelpers(&b, s)
	if s.PreservesUnknown() {
		b.WriteString(cppPreserve)
	}
	cppDecoder(&b, s)
	if hasBinary(s) {
		b.WriteString(cppBinary)
	}
	b.WriteString("\n}  // namespace detail\n")
	tail := ""
	if s.Encoding.TrailingNewline() {
		tail = "    out += '\\n';\n"
	}
	if s.Document != "" && len(s.Imports) == 0 {
		fmt.Fprintf(&b, "\ninline std::string encode(const %s& v) {\n    std::string out;\n    detail::enc_%s(out, v, 0);\n%s    return out;\n}\n",
			s.Document, cppFn(s.Document), tail)
	}
	cppDocumentDecoder(&b, s)
	cppJSONAPI(&b, s)
	cppProtocol(&b, s)
	cppService(&b, s)
	configCatalogueCpp(&b, s)
	cppReceiver(&b, s)
	b.WriteString("\n}  // namespace rec\n")
	return b.String()
}

func cppVocabulary(b *strings.Builder, s *Definition) {
	for _, en := range s.Enums {
		closed := en.Ann["unknown"] == "refuse"
		if closed {
			name := upperCamelName(en.Name)
			fmt.Fprintf(b, "\nenum class %s : std::int32_t {\n", name)
			for i, m := range en.Members {
				fmt.Fprintf(b, "    %s = %d,\n", upperCamelName(m.Name), i+1)
			}
			b.WriteString("};\n")
			fmt.Fprintf(b, "\n// The member's name on the wire; empty for a value that names no member.\ninline constexpr std::string_view wire_name(%s value) {\n    switch (value) {\n", name)
			for _, m := range en.Members {
				fmt.Fprintf(b, "        case %s::%s: return %q;\n", name, upperCamelName(m.Name), m.WireName())
			}
			b.WriteString("    }\n    return {};\n}\n")
			fmt.Fprintf(b, "\n// The member a wire name spells; empty for a name this vocabulary refuses.\ninline std::optional<%s> %s(std::string_view name) {\n", name, cppParseName(&en))
			for _, m := range en.Members {
				fmt.Fprintf(b, "    if (name == %q) return %s::%s;\n", m.WireName(), name, upperCamelName(m.Name))
			}
			b.WriteString("    return std::nullopt;\n}\n")
			fmt.Fprintf(b, "\n// A member equals its wire name, so code holding the contract's word compares directly.\ninline constexpr bool operator==(%[1]s value, std::string_view name) { return wire_name(value) == name; }\ninline constexpr bool operator!=(%[1]s value, std::string_view name) { return wire_name(value) != name; }\ninline constexpr bool operator==(std::string_view name, %[1]s value) { return wire_name(value) == name; }\ninline constexpr bool operator!=(std::string_view name, %[1]s value) { return wire_name(value) != name; }\n", name)
		}
		fmt.Fprintf(b, "\ninline const std::vector<std::string> %s = {", cppConstant(en.Name, "names"))
		for i, m := range en.Members {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(b, "%q", m.WireName())
		}
		b.WriteString("};\n")
		if !closed {
			for _, m := range en.Members {
				fmt.Fprintf(b, "inline constexpr std::string_view %s = %q;\n", cppConstant(en.Name, m.Name), m.WireName())
			}
		}
		for _, key := range en.MemberAnn() {
			fmt.Fprintf(b, "inline const std::map<std::string, std::string> %s = {\n", cppConstant(en.Name, key))
			for _, m := range en.Members {
				if v, ok := m.Ann[key]; ok {
					fmt.Fprintf(b, "    {%q, %q},\n", m.WireName(), v)
				}
			}
			b.WriteString("};\n")
		}
	}
	for _, c := range s.Consts {
		if c.StringScalar() {
			fmt.Fprintf(b, "\ninline constexpr std::string_view %s{%s, %d};\n", cppConstant(c.Name), constantString(c.Strings[0], "cpp"), len(c.Strings[0]))
			continue
		}
		if c.Scalar() {
			value := strconv.FormatInt(c.Ints[0], 10)
			if c.Type == "i64" {
				value = cppInt64(value)
			}
			fmt.Fprintf(b, "\ninline constexpr std::int%s_t %s = %s;\n", c.Type[1:], cppConstant(c.Name), value)
			continue
		}
		if c.Type == "list<i32>" {
			fmt.Fprintf(b, "\ninline const std::vector<std::int32_t> %s = {", cppConstant(c.Name))
			for i, n := range c.Ints {
				if i > 0 {
					b.WriteString(", ")
				}
				fmt.Fprintf(b, "%d", n)
			}
		} else {
			fmt.Fprintf(b, "\ninline const std::vector<std::string> %s = {", cppConstant(c.Name))
			for i, v := range c.Strings {
				if i > 0 {
					b.WriteString(", ")
				}
				fmt.Fprintf(b, "%q", v)
			}
		}
		b.WriteString("};\n")
	}
}

func cppEncoder(b *strings.Builder, s *Definition, st Struct, flat bool) {
	p := plan(st)
	if flat {
		fmt.Fprintf(b, "\ninline void enc_wire_%s(std::string& out, const %s& v) {\n", cppFn(st.Name), st.Name)
	} else {
		fmt.Fprintf(b, "\ninline void enc_%s(std::string& out, const %s& v, int depth) {\n", cppFn(st.Name), st.Name)
	}
	if st.CodecDepthLimit > 0 && !flat {
		fmt.Fprintf(b, "if(depth<0||depth>=%d)throw Refusal(\"depth_exceeded\",0);\n", st.CodecDepthLimit)
	}
	if len(st.Fields) == 0 {
		b.WriteString("    (void)v;\n")
		if !flat {
			b.WriteString("    (void)depth;\n")
		}
	}
	emitMaxEncodedStart(b, st, "cpp")
	emitEqualities(b, st, "cpp", true)
	for _, f := range st.Fields {
		if cppClosedEnumList(f) {
			fmt.Fprintf(b, "    for (const auto item : v.%s) if (wire_name(item).empty()) throw Refusal(\"bad_enum\", 0);\n", f.Ident("cpp"))
			continue
		}
		if !cppClosedEnum(f) {
			continue
		}
		e := "v." + f.Ident("cpp")
		switch f.Omit {
		case "absent":
			fmt.Fprintf(b, "    if (%s.has_value() && wire_name(*%s).empty()) throw Refusal(\"bad_enum\", 0);\n", e, e)
		case "never":
			fmt.Fprintf(b, "    if (wire_name(%s).empty()) throw Refusal(\"bad_enum\", 0);\n", e)
		default:
			fmt.Fprintf(b, "    if (%s != %s{} && wire_name(%s).empty()) throw Refusal(\"bad_enum\", 0);\n", e, cppEnumName(f.EnumType), e)
		}
	}
	b.WriteString("    out += '{';\n")
	if p.flag {
		b.WriteString("    bool first = true;\n")
	}
	for i, f := range st.Fields {
		e := "v." + f.Ident("cpp")
		ind := "    "
		if f.Omit != "never" {
			fmt.Fprintf(b, "    if (%s) {\n", cppPresent(s, f, e))
			ind = "        "
		}
		switch p.before[i] {
		case "always":
			fmt.Fprintf(b, "%sout += ',';\n", ind)
		case "flag":
			fmt.Fprintf(b, "%sif (!first) out += ',';\n", ind)
		}
		if p.clears(i) {
			fmt.Fprintf(b, "%sfirst = false;\n", ind)
		}
		if flat {
			fmt.Fprintf(b, "%sesc(out, %q);\n%sout += ':';\n", ind, f.Name, ind)
			fmt.Fprintf(b, "%s%s\n", ind, cppValueFlat(s, f, e))
		} else {
			fmt.Fprintf(b, "%sout += '\\n';\n%spad(out, depth + 1);\n", ind, ind)
			fmt.Fprintf(b, "%sesc(out, %q);\n%sout += \": \";\n", ind, f.Name, ind)
			fmt.Fprintf(b, "%s%s\n", ind, cppValue(s, f, e))
		}
		if f.Omit != "never" {
			b.WriteString("    }\n")
		}
		emitMaxEncodedEnd(b, st, "cpp")
	}
	if st.PreservesUnknown() {
		fmt.Fprintf(b, "    first = extra_fields(out, v.extras, {%s}, depth, first);\n", quotedFieldNames(st))
	}
	if !flat {
		switch {
		case p.closeAlways:
			b.WriteString("    out += '\\n';\n    pad(out, depth);\n")
		case len(st.Fields) > 0 || st.PreservesUnknown():
			b.WriteString("    if (!first) { out += '\\n'; pad(out, depth); }\n")
		}
	}
	b.WriteString("    out += '}';\n")
	emitMaxEncodedEnd(b, st, "cpp")
	b.WriteString("}\n")
}

func cppType(s *Definition, f Field) string {
	if scalarAbsent(f) {
		f.Omit = "never"
		return "std::optional<" + cppType(s, f) + ">"
	}
	if cppClosedEnumList(f) {
		return "std::vector<" + cppEnumName(f.EnumType) + ">"
	}
	if cppClosedEnum(f) {
		if f.Omit == "absent" {
			return "std::optional<" + cppEnumName(f.EnumType) + ">"
		}
		return cppEnumName(f.EnumType)
	}
	if enumAbsent(f) {
		return "std::optional<std::string>"
	}
	switch f.Type {
	case "binary":
		if f.Omit == "absent" {
			return "std::optional<std::vector<std::uint8_t>>"
		}
		return "std::vector<std::uint8_t>"
	case "string":
		return "std::string"
	case "i32":
		return "std::int32_t"
	case "i64":
		return "std::int64_t"
	case "bool":
		return "bool"
	case "json":
		return "Raw"
	case "list<string>":
		return "std::vector<std::string>"
	case "map<string,json>":
		return "std::map<std::string, Raw>"
	case "list<json>":
		return "std::vector<Raw>"
	case "map<string,string>":
		return "std::map<std::string, std::string>"
	}
	if elem := s.Repeated(f.Type); elem != "" {
		return "std::vector<" + cppTypeName(s, elem) + ">"
	}
	if f.Omit == "absent" {
		return "std::optional<" + cppTypeName(s, f.Type) + ">"
	}
	return cppTypeName(s, f.Type)
}

func cppInit(f Field) string {
	if scalarAbsent(f) {
		return ""
	}
	if cppClosedEnum(f) && f.Omit != "absent" {
		return "{}"
	}
	switch f.Type {
	case "i32", "i64":
		return " = 0"
	case "bool":
		return " = false"
	}
	return ""
}

func cppPresent(s *Definition, f Field, e string) string {
	if cppClosedEnum(f) {
		if f.Omit == "absent" {
			return e + ".has_value()"
		}
		return e + " != " + cppEnumName(f.EnumType) + "{}"
	}
	if f.Omit == "absent" && (s.IsStruct(f.Type) || f.Type == "binary" || enumAbsent(f) || scalarAbsent(f)) {
		return e + ".has_value()"
	}
	switch f.Type {
	case "i32", "i64":
		return e + " != 0"
	case "bool":
		return e
	}
	return "!" + e + ".empty()"
}

func cppValue(s *Definition, f Field, e string) string {
	if scalarAbsent(f) {
		e = "*" + e
	}
	if cppClosedEnumList(f) {
		return "enum_strs(out, " + e + ", depth + 1);"
	}
	if cppClosedEnum(f) {
		if f.Omit == "absent" {
			return "esc(out, std::string(wire_name(*" + e + ")));"
		}
		return "esc(out, std::string(wire_name(" + e + ")));"
	}
	if enumAbsent(f) {
		return "esc(out, *" + e + ");"
	}
	if f.Type == "json" && f.Ann["service_raw"] == "true" {
		return "out += " + e + ";"
	}
	if f.Grammar.Named() {
		return "esc(out, write_timestamp(" + e + "));"
	}
	switch f.Type {
	case "binary":
		if f.Omit == "absent" {
			e = "*" + e
		}
		return "esc(out, encode_binary(" + e + "));"
	case "string":
		return "esc(out, " + e + ");"
	case "i32", "i64":
		return "num(out, " + e + ");"
	case "bool":
		return "out += " + e + ` ? "true" : "false";`
	case "json":
		return "raw(out, " + e + ", depth + 1);"
	case "list<string>":
		return "strs(out, " + e + ", depth + 1);"
	case "map<string,json>":
		return "rawmap(out, " + e + ", depth + 1);"
	case "map<string,string>":
		return "strmap(out, " + e + ", depth + 1);"
	}
	if elem := s.Repeated(f.Type); elem != "" {
		return "enc_list<" + cppTypeName(s, elem) + ">(out, " + e + ", depth + 1, enc_" + cppFn(elem) + ");"
	}
	if f.Omit == "absent" {
		return "enc_" + cppFn(f.Type) + "(out, *" + e + ", depth + 1);"
	}
	return "enc_" + cppFn(f.Type) + "(out, " + e + ", depth + 1);"
}

func cppDocumentDecoder(b *strings.Builder, s *Definition) {
	if s.Document == "" {
		return
	}
	fmt.Fprintf(b, "\ninline %s decode(std::string_view data) {\n    detail::Reader r{data};\n    r.skip_ws();\n", s.Document)
	fmt.Fprintf(b, "    %s v = detail::decode_%s(r);\n    r.skip_ws();\n", s.Document, cppFn(s.Document))
	b.WriteString("    if (r.pos < r.buf.size()) r.refuse(\"trailing_bytes\");\n")
	b.WriteString(membersOneCheck(s, "cpp"))
	if s.Vocab != nil {
		b.WriteString("    detail::derive(r, v);\n")
	}
	b.WriteString("    return v;\n}\n")
}

func cppStruct(b *strings.Builder, s *Definition, st Struct) {
	fmt.Fprintf(b, "\n%sstruct %s {\n", structDoc(st, "// "), st.Name)
	for _, f := range st.Fields {
		fmt.Fprintf(b, "    %s %s%s;\n", cppType(s, f), f.Ident("cpp"), cppInit(f))
	}
	if st.PreservesUnknown() {
		b.WriteString("    std::map<std::string, Raw> extras;\n")
	}
	b.WriteString("};\n")
}

// cppStructOrder puts complete member types before the structs that contain
// them. std::optional<T> and std::vector<T> require T to be complete, so a
// forward declaration cannot repair schema declaration order here.
func cppStructOrder(s *Definition, carriers map[string]bool, wantCarrier bool) []Struct {
	var out []Struct
	state := map[string]uint8{}
	var visit func(string)
	visit = func(name string) {
		if _, foreign := s.Foreign[name]; foreign {
			return
		}
		if state[name] != 0 || carriers[name] != wantCarrier {
			return
		}
		st := s.Struct(name)
		if st == nil {
			return
		}
		state[name] = 1
		for _, f := range st.Fields {
			dep := f.Type
			if e := s.Repeated(f.Type); e != "" {
				dep = e
			}
			if s.IsStruct(dep) && state[dep] != 1 {
				visit(dep)
			}
		}
		state[name] = 2
		out = append(out, *st)
	}
	for _, st := range s.Structs {
		visit(st.Name)
	}
	return out
}

func cppTypeName(s *Definition, name string) string {
	if imp, ok := s.Foreign[name]; ok {
		return "::" + strings.ReplaceAll(namespaceFor(imp.Def.Namespaces, "cpp"), ".", "::") + "::" + imp.Name
	}
	return name
}

func cppFn(record string) string { return snakeName(record) }

func cppEnumName(en *Enum) string { return upperCamelName(en.Name) }

func cppParseName(en *Enum) string { return "parse_" + snakeName(en.Name) }

func cppClosedEnum(f Field) bool {
	return f.EnumType != nil && !f.EnumList && f.EnumType.Ann["unknown"] == "refuse"
}
func cppClosedEnumList(f Field) bool {
	return f.EnumType != nil && f.EnumList && f.EnumType.Ann["unknown"] == "refuse"
}

func cppWireLocal(f Field) string { return "wire_" + strings.TrimSuffix(f.Ident("cpp"), "_") }

// cppWindowsMacroWords are identifiers a Windows SDK header defines as macros
// (<objbase.h> defines interface as struct). A generated header that spells
// one undefines it after its includes and restores it at its end, so a member
// named interface compiles beside <windows.h>.
var cppWindowsMacroWords = regexp.MustCompile(`\binterface\b`)

func cppGuardMacros(body string) string {
	if !cppWindowsMacroWords.MatchString(body) {
		return body
	}
	at := strings.LastIndex(body, "\n#include ")
	if at < 0 {
		return body
	}
	end := strings.Index(body[at+1:], "\n") + at + 2
	return body[:end] + "#pragma push_macro(\"interface\")\n#undef interface\n" + body[end:] + "#pragma pop_macro(\"interface\")\n"
}

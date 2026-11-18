// The shared message-list fixture through the C++ library: each stored list
// splits into its messages, encodes again to the same bytes and digest, and
// each part digest hashes its raw text.
#include <abstraction/inference/chat_store.hpp>
#include <cstdio>
#include <fstream>
#include <iterator>
#include <sstream>
#include <string>
#include <vector>

namespace {
namespace cs = abstraction::inference::chat_store_detail;
namespace api = abstraction::inference::api;

// strings is every JSON string value in text, in order, decoded.
std::vector<std::string> strings(const std::string& text) {
 std::vector<std::string> out;
 auto put = [](std::string& s, unsigned cp) {
  if (cp < 0x80) s.push_back(char(cp));
  else if (cp < 0x800) { s.push_back(char(0xC0 | (cp >> 6))); s.push_back(char(0x80 | (cp & 63))); }
  else if (cp < 0x10000) { s.push_back(char(0xE0 | (cp >> 12))); s.push_back(char(0x80 | ((cp >> 6) & 63))); s.push_back(char(0x80 | (cp & 63))); }
  else { s.push_back(char(0xF0 | (cp >> 18))); s.push_back(char(0x80 | ((cp >> 12) & 63))); s.push_back(char(0x80 | ((cp >> 6) & 63))); s.push_back(char(0x80 | (cp & 63))); }
 };
 for (std::size_t i = 0; i < text.size(); ++i) {
  if (text[i] != '"') continue;
  std::string s;
  for (++i; text[i] != '"'; ++i) {
   if (text[i] != '\\') { s.push_back(text[i]); continue; }
   const char e = text[++i];
   if (e == 'n') s.push_back('\n'); else if (e == 't') s.push_back('\t'); else if (e == 'r') s.push_back('\r');
   else if (e == 'b') s.push_back('\b'); else if (e == 'f') s.push_back('\f');
   else if (e == 'u') {
    unsigned cp = std::stoul(text.substr(i + 1, 4), nullptr, 16); i += 4;
    if (cp >= 0xD800 && cp < 0xDC00 && text[i + 1] == '\\' && text[i + 2] == 'u') {
     const unsigned lo = std::stoul(text.substr(i + 3, 4), nullptr, 16); i += 6;
     cp = 0x10000 + ((cp - 0xD800) << 10) + (lo - 0xDC00);
    }
    put(s, cp);
   } else s.push_back(e);
  }
  out.push_back(std::move(s));
 }
 return out;
}

int failures = 0;
void check(bool ok, const std::string& what) { if (!ok) { std::fprintf(stderr, "FAIL: %s\n", what.c_str()); ++failures; } }
}

int main(int argc, char** argv) {
 check(cs::digest_of("abc") == "sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad", "SHA-256 of abc");
 check(cs::digest_of(std::string(1000000, 'a')) == "sha256:cdc76e5c9914fb9281a1c7e284d73e67f1809a48a497200e046d39ccc7112cd0", "SHA-256 of a million a");
 std::ifstream in(argc > 1 ? argv[1] : "message_lists.json", std::ios::binary);
 const std::string text((std::istreambuf_iterator<char>(in)), {});
 check(!text.empty(), "fixture read");
 const auto s = strings(text);
 int lists = 0, parts = 0;
 for (std::size_t i = 0; i + 3 < s.size(); ++i) {
  if (s[i] == "encoded" && s[i + 2] == "digest") {
   const auto& encoded = s[i + 1];
   std::vector<cs::Item> items;
   std::size_t at = 1;
   while (at < encoded.size() && encoded[at - 1] != ']') {
    std::size_t n = 0;
    auto m = api::detail::decode_chat_message_at(std::string_view(encoded).substr(at), 1, 64, n);
    items.push_back(cs::Item{std::move(m), n});
    at += n + 1;
   }
   check(cs::list_bytes(items) == encoded, "list " + std::to_string(lists) + " encodes again to its bytes");
   check(cs::digest_of(encoded) == s[i + 3], "list " + std::to_string(lists) + " digest");
   ++lists;
  }
  if (s[i] == "text" && s[i + 2] == "digest" && i > 0 && s[i - 1] != "kind") {
   check(cs::digest_of(s[i + 1]) == s[i + 3], "part " + std::to_string(parts) + " digest");
   ++parts;
  }
 }
 check(lists == 2 && parts == 2, "fixture names 2 lists and 2 parts, read " + std::to_string(lists) + " and " + std::to_string(parts));
 if (failures) return 1;
 std::printf("message lists: %d lists, %d parts match\n", lists, parts);
 return 0;
}

package main

import (
	"path/filepath"
	"testing"
)

func init() {
	addListLane("cpp", func(t *testing.T, d *Definition) {
		dir := t.TempDir()
		scenarios := listFixture(t, dir)
		writeNamespaceFile(t, dir, "rec.h", genCpp(d))
		writeNamespaceFile(t, dir, "runner.cpp", listCppRunner)
		runListProbe(t, dir, "g++", "-std=c++17", "runner.cpp", "-o", "probe.exe")
		judgeListRun(t, scenarios, runListProbe(t, dir, filepath.Join(dir, "probe.exe")))
	})
}

// The C++ runner reads the script with the same small scanner as Rust's.
const listCppRunner = `#include "rec.h"
#include <fstream>
#include <iostream>
#include <sstream>
namespace r = rec;
static std::string field(const std::string& obj, const std::string& key) {
  auto at = obj.find("\"" + key + "\":");
  if (at == std::string::npos) return "";
  at += key.size() + 3;
  std::string out;
  if (obj[at] == '"') {
    for (std::size_t i = at + 1; i < obj.size(); ++i) {
      char c = obj[i];
      if (c == '\\') { char n = obj[++i]; if (n == 'n') out += '\n'; else if (n == 'u') { out += char(std::stoi(obj.substr(i + 1, 4), nullptr, 16)); i += 4; } else out += n; }
      else if (c == '"') break;
      else out += c;
    }
    return out;
  }
  while (at < obj.size() && obj[at] >= '0' && obj[at] <= '9') out += obj[at++];
  return out;
}
static std::string array(const std::string& obj, const std::string& key) {
  auto at = obj.find("\"" + key + "\":[") + key.size() + 4;
  int depth = 1; bool quoted = false, escaped = false;
  for (std::size_t i = at; i < obj.size(); ++i) {
    char c = obj[i];
    if (quoted) { if (escaped) escaped = false; else if (c == '\\') escaped = true; else if (c == '"') quoted = false; continue; }
    if (c == '"') quoted = true; else if (c == '[') ++depth; else if (c == ']' && --depth == 0) return obj.substr(at, i - at);
  }
  throw std::runtime_error("unterminated array");
}
static std::vector<std::string> objects(const std::string& list) {
  std::vector<std::string> out; int depth = 0; std::size_t start = 0; bool quoted = false, escaped = false;
  for (std::size_t i = 0; i < list.size(); ++i) {
    char c = list[i];
    if (quoted) { if (escaped) escaped = false; else if (c == '\\') escaped = true; else if (c == '"') quoted = false; continue; }
    if (c == '"') quoted = true; else if (c == '{') { if (depth++ == 0) start = i; } else if (c == '}' && --depth == 0) out.push_back(list.substr(start, i - start + 1));
  }
  return out;
}
static std::string quote(const std::string& s) { std::string o = "\""; for (char c : s) { if (c == '"' || c == '\\') o += '\\'; o += c; } return o + "\""; }
struct StandIn {
  std::vector<std::pair<std::string, std::string>> calls; std::int64_t limit; std::string key; std::size_t n = 0; std::string bad;
  std::string exchange_frame(std::string_view raw) {
    std::string q; for (char c : raw) if (c != ' ' && c != '\n' && c != '\r' && c != '\t') q += c;
    if (n >= calls.size()) { bad = "a call past the script"; throw std::runtime_error(bad); }
    auto& c = calls[n++];
    if (field(q, key) != c.first || field(q, "limit") != std::to_string(limit)) bad = "call " + std::to_string(n) + " sent " + q;
    return c.second;
  }
};
template <class F> static std::string describe(F&& f) {
  try { f(); } catch (const r::ListRefusal<r::EntryPage>& e) { return "refused:" + e.outcome; } catch (const r::ListRefusal<r::ShelfPage>& e) { return "refused:" + e.outcome; } catch (const r::ServiceError& e) { return "error:" + e.code; } catch (const std::exception& e) { return std::string("untyped:") + e.what(); }
  return "";
}
int main() {
  std::ifstream in("script.json"); std::stringstream buf; buf << in.rdbuf(); std::string script = buf.str();
  std::int64_t limit = std::stoll(field(script, "limit"));
  std::string report = "{"; bool first = true;
  for (auto& sc : objects(array(script, "scenarios"))) {
    std::vector<std::pair<std::string, std::string>> calls;
    for (auto& c : objects(array(sc, "calls"))) calls.emplace_back(field(c, "cursor"), field(c, "reply"));
    std::string stop = field(sc, "stop_after"); std::size_t stop_after = stop.empty() ? 0 : std::stoul(stop);
    std::string key = field(sc, "field");
    if (field(sc, "method") == "ObserveEntries") {
      StandIn follow{calls, limit, key};
      r::BookClient<StandIn> client(follow);
      auto it = client.observe_entries_pages(field(sc, "start"), limit, 0);
      std::vector<std::string> steps; std::size_t given = 0; std::string end = "end";
      for (;;) {
        std::optional<r::EntryPage> page;
        bool restart = false;
        std::string failure = describe([&] { try { page = it.next(); } catch (const r::ListRestart&) { restart = true; } });
        if (restart) { steps.push_back("restart"); continue; }
        if (!failure.empty()) { end = failure; break; }
        if (!page) break;
        std::string ids; for (std::size_t i = 0; i < page->entries.size(); ++i) ids += (i ? "," : "") + page->entries[i].id;
        steps.push_back(std::string(r::wire_name(page->outcome)) + ":" + ids);
        if (++given == stop_after) { end = "stopped"; it.close(); break; }
      }
      steps.push_back(end);
      std::string list; for (std::size_t i = 0; i < steps.size(); ++i) list += (i ? "," : "") + quote(steps[i]);
      report += (first ? "" : ",") + quote(field(sc, "name")) + ":{\"steps\":[" + list + "],\"steps_calls\":" + std::to_string(follow.n) + ",\"bad\":" + quote(follow.bad) + "}";
      first = false;
      continue;
    }
    if (field(sc, "method") == "ListShelves") {
      StandIn pages{calls, limit, key};
      r::BookClient<StandIn> shelves(pages);
      auto it = shelves.list_shelves_pages(limit);
      auto ids = [](const std::vector<r::Entry>& list) { std::string o; for (std::size_t i = 0; i < list.size(); ++i) o += (i ? "," : "") + list[i].id; return o; };
      std::vector<std::string> steps; std::string end = "end";
      for (;;) {
        std::optional<r::ShelfPage> page;
        bool restart = false;
        std::string failure = describe([&] { try { page = it.next(); } catch (const r::ListRestart&) { restart = true; } });
        if (restart) { steps.push_back("restart"); continue; }
        if (!failure.empty()) { end = failure; break; }
        if (!page) break;
        steps.push_back("page:" + ids(page->books) + "|" + ids(page->notes));
      }
      steps.push_back(end);
      std::string list; for (std::size_t i = 0; i < steps.size(); ++i) list += (i ? "," : "") + quote(steps[i]);
      report += (first ? "" : ",") + quote(field(sc, "name")) + ":{\"pages\":[" + list + "],\"pages_calls\":" + std::to_string(pages.n) + ",\"bad\":" + quote(pages.bad) + "}";
      first = false;
      continue;
    }
    StandIn items{calls, limit, key};
    r::BookClient<StandIn> client(items);
    auto it = client.list_entries_items(limit);
    std::vector<std::string> steps; std::size_t given = 0; std::string end = "end";
    for (;;) {
      std::optional<r::Entry> item;
      bool restart = false;
      std::string failure = describe([&] { try { item = it.next(); } catch (const r::ListRestart&) { restart = true; } });
      if (restart) { steps.push_back("restart"); continue; }
      if (!failure.empty()) { end = failure; break; }
      if (!item) break;
      steps.push_back("item:" + item->id);
      if (++given == stop_after) { end = "stopped"; it.close(); break; }
    }
    steps.push_back(end);
    StandIn all{calls, limit, key};
    r::BookClient<StandIn> all_client(all);
    std::string summary;
    std::string failure = describe([&] { auto got = all_client.list_entries_all(limit); summary = "all:"; for (std::size_t i = 0; i < got.size(); ++i) summary += (i ? "," : "") + got[i].id; });
    if (!failure.empty()) summary = failure;
    std::string list; for (std::size_t i = 0; i < steps.size(); ++i) list += (i ? "," : "") + quote(steps[i]);
    report += (first ? "" : ",") + quote(field(sc, "name")) + ":{\"items\":[" + list + "],\"items_calls\":" + std::to_string(items.n) + ",\"all\":" + quote(summary) + ",\"all_calls\":" + std::to_string(all.n) + ",\"bad\":" + quote(items.bad + all.bad) + "}";
    first = false;
  }
  std::cout << report << "}";
}
`

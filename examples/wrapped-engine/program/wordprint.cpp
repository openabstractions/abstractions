// Wordprint turns texts into vectors without a neural network. Each word and
// each of its letter groups adds a signed weight to one of N buckets, chosen
// by a hash; the vector is scaled to length one. Texts that share words or
// word parts point the same way.
//
// It is a plain console program and knows nothing about its caller:
//
//   wordprint <model file>
//
// It prints "wordprint <version> model <name> <version> dimensions <N>" and
// then answers one request after another until its input ends:
//
//   EMBED <byte count>\n<that many bytes of UTF-8 text>
//   OK <words> <N numbers>\n      or      ERROR <message>\n
#include <cmath>
#include <cstdint>
#include <cstdio>
#include <fstream>
#include <iostream>
#include <map>
#include <set>
#include <sstream>
#include <string>
#include <vector>
#ifdef _WIN32
#include <fcntl.h>
#include <io.h>
#endif

namespace {
#ifndef ENGINE_VERSION
#error "build with /DENGINE_VERSION=\"X.Y.Z\""
#endif
constexpr std::size_t kMaxText = std::size_t{1} << 21;

std::uint64_t fnv1a(const std::string& data) {
    std::uint64_t h = 14695981039346656037ull;
    for (unsigned char c : data) h = (h ^ c) * 1099511628211ull;
    // FNV's high bits move little for short words; one mixing step spreads them.
    h ^= h >> 32;
    h *= 0xd6e8feb86659fd93ull;
    return h ^ (h >> 32);
}

struct Model {
    std::string name, version;
    std::size_t dimensions = 0;
    double word = 0, common = 0;
    std::map<std::size_t, double> grams;  // letters in a group, and its weight
    std::set<std::string> common_words;
};

// load reads a model file: lines of "key value...", closed by "checksum" with
// the FNV-1a sum of everything before that line. It returns an error or "".
std::string load(const char* path, Model& m) {
    std::ifstream file(path, std::ios::binary);
    if (!file) return "cannot read the model file";
    const std::string text((std::istreambuf_iterator<char>(file)), std::istreambuf_iterator<char>());
    const std::size_t end = text.rfind("checksum ");
    if (text.rfind("wordprint-model 1\n", 0) != 0 || end == std::string::npos) return "this is no Wordprint model file";
    char sum[17];
    std::snprintf(sum, sizeof sum, "%016llx", static_cast<unsigned long long>(fnv1a(text.substr(0, end))));
    if (text.compare(end + 9, 16, sum) != 0) return "the model file is damaged: its checksum differs";
    std::istringstream lines(text.substr(0, end));
    for (std::string line; std::getline(lines, line);) {
        std::istringstream in(line);
        std::string key, value;
        in >> key;
        if (key == "name") in >> m.name;
        if (key == "version") in >> m.version;
        if (key == "dimensions") in >> m.dimensions;
        if (key == "word") in >> m.word;
        if (key == "common") for (in >> m.common; in >> value;) m.common_words.insert(value);
        if (key == "gram") {
            std::size_t letters = 0;
            in >> letters;
            in >> m.grams[letters];
        }
    }
    if (m.name.empty() || m.version.empty() || m.dimensions < 8 || m.dimensions > 4096) return "the model file lacks a name, a version or dimensions";
    return "";
}

// words splits text at everything but letters, digits and UTF-8 beyond ASCII.
std::vector<std::string> words(const std::string& text) {
    std::vector<std::string> out;
    std::string word;
    for (unsigned char c : text + " ") {
        if (c >= 'A' && c <= 'Z') c = static_cast<unsigned char>(c + 32);
        if ((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c >= 0x80) word += static_cast<char>(c);
        else if (!word.empty()) out.push_back(std::move(word)), word.clear();
    }
    return out;
}

std::vector<double> embed(const Model& m, const std::vector<std::string>& text) {
    std::map<std::string, double> features;
    for (const std::string& word : text) {
        const double scale = m.common_words.count(word) ? m.common : 1.0;
        features["w" + word] += scale * m.word;
        const std::string edged = "<" + word + ">";
        for (const auto& [letters, weight] : m.grams)
            for (std::size_t at = 0; at + letters <= edged.size(); ++at) features["g" + edged.substr(at, letters)] += scale * weight;
    }
    std::vector<double> v(m.dimensions);
    for (const auto& [feature, weight] : features) {
        const std::uint64_t h = fnv1a(feature);
        v[h % m.dimensions] += (h >> 63 ? -1.0 : 1.0) * std::sqrt(weight);
    }
    double length = 0;
    for (double x : v) length += x * x;
    if (length == 0) {
        v[0] = 1;  // a text without words still has a direction
        return v;
    }
    for (double& x : v) x /= std::sqrt(length);
    return v;
}
}  // namespace

int main(int argc, char** argv) {
    if (argc != 2) return std::fprintf(stderr, "usage: wordprint <model file>\n"), 2;
    Model model;
    if (const std::string problem = load(argv[1], model); !problem.empty())
        return std::fprintf(stderr, "wordprint: %s: %s\n", argv[1], problem.c_str()), 2;
#ifdef _WIN32
    _setmode(_fileno(stdin), _O_BINARY);
    _setmode(_fileno(stdout), _O_BINARY);
#endif
    std::printf("wordprint %s model %s %s dimensions %zu\n", ENGINE_VERSION, model.name.c_str(), model.version.c_str(), model.dimensions);
    std::fflush(stdout);
    for (std::string line; std::getline(std::cin, line);) {
        std::istringstream in(line);
        std::string verb;
        std::size_t size = 0;
        if (!(in >> verb >> size) || verb != "EMBED" || size > kMaxText) {
            std::printf("ERROR expected EMBED and a byte count of at most %zu\n", kMaxText);
            std::fflush(stdout);
            return 1;  // the bytes that follow can no longer be told apart
        }
        std::string text(size, '\0');
        if (!std::cin.read(&text[0], static_cast<std::streamsize>(size))) return 1;
        const std::vector<std::string> split = words(text);
        std::printf("OK %zu", split.size());
        for (double x : embed(model, split)) std::printf(" %.9g", x);
        std::printf("\n");
        std::fflush(stdout);
    }
    return 0;
}

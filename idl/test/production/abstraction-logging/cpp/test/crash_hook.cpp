// The generated C++ crash hook (logging.thrift CrashReporter.Report,
// crash_hook = "true"). Each case runs in a child copy of this program,
// because std::terminate ends the process. The child installs a terminate
// handler of its own first, then the generated hook over the generated client
// and dispatcher; the report crosses the real encoder and decoder. Its own
// handler records that it ran and exits 7. The parent checks the recorded
// Crash and that the earlier handler ran.
//
//   crash_hook                 run every case
//   crash_hook child CASE OUT  one case, writing what happened to OUT
#include <abstraction/logging/rec.h>

#include <cstdio>
#include <cstdlib>
#include <fstream>
#include <iostream>
#include <iterator>
#include <memory>
#include <stdexcept>
#include <string>
#include <vector>
#ifndef _WIN32
#include <sys/wait.h>
#endif

namespace logging = abstraction::logging;

namespace {

std::string out_path;

void append(const std::string& line) {
    std::ofstream out(out_path, std::ios::binary | std::ios::app);
    out << line << '\n';
}

std::string escape(const std::string& s) {
    std::string out;
    for (char c : s) out += c == '\n' ? std::string("\\n") : c == '\r' ? std::string("\\r") : std::string(1, c);
    return out;
}

struct Recorder : logging::CrashReporter {
    bool fail = false;
    bool terminate_inside = false;
    std::string report(const logging::Crash& crash) override {
        append("report");
        append("kind=" + crash.kind);
        append("value=" + escape(crash.value));
        append("program=" + escape(crash.program));
        append("thread=" + crash.thread);
        append("stack_bytes=" + std::to_string(crash.stack.size()));
        append("stack=" + escape(crash.stack));
        if (terminate_inside) std::terminate();
        if (fail) throw std::runtime_error("provider unreachable");
        return std::string(logging::kCrashOutcomeRecorded);
    }
};

// A transport whose exchange is the generated dispatcher in this process.
struct LoopTransport {
    logging::CrashReporterDispatcher* dispatcher;
    std::string exchange_frame(std::string_view frame) { return dispatcher->exchange_frame(frame); }
};

struct Bound {
    Recorder recorder;
    logging::CrashReporterDispatcher dispatcher{recorder};
    LoopTransport transport{&dispatcher};
    logging::CrashReporterClient<LoopTransport> client{transport};
};

[[noreturn]] void previous_handler() {
    append("previous handler ran");
    std::_Exit(7);
}

#if defined(_MSC_VER)
__declspec(noinline)
#else
__attribute__((noinline))
#endif
void force_crash(const std::string& message) {
    throw std::runtime_error(message);
}

std::string repeat(const std::string& unit, int n) {
    std::string s;
    for (int i = 0; i < n; ++i) s += unit;
    return s;
}

const std::string kE = "\xC3\xA9";  // U+00E9, two bytes

int child(const std::string& which) {
    std::remove(out_path.c_str());
    std::set_terminate(previous_handler);
    auto bound = std::make_shared<Bound>();
    std::shared_ptr<logging::CrashReporter> reporter(bound, &bound->client);
    const std::string program = which == "long" ? "p" + repeat(kE, 200) : "hook-cpp";
    if (which == "twice") logging::install_crash_hook(reporter, "first");
    logging::install_crash_hook(reporter, program);
    if (which == "fail") bound->recorder.fail = true;
    if (which == "reentrant") bound->recorder.terminate_inside = true;
    if (which == "fatal") std::terminate();
    if (which == "other") throw 42;
    if (which == "long") force_crash("x" + repeat(kE, 10000));
    force_crash("forced crash from cpp");
    return 0;
}

int run_child(const std::string& self, const std::string& which, const std::string& out) {
    std::string command = "\"" + self + "\" child " + which + " \"" + out + "\"";
#ifdef _WIN32
    command = "\"" + command + "\"";
#endif
    std::fflush(nullptr);
    const int status = std::system(command.c_str());
#ifdef _WIN32
    return status;
#else
    return WIFEXITED(status) ? WEXITSTATUS(status) : -1;
#endif
}

std::vector<std::string> lines_of(const std::string& path) {
    std::ifstream in(path, std::ios::binary);
    std::vector<std::string> lines;
    for (std::string line; std::getline(in, line);) lines.push_back(line);
    return lines;
}

std::string field(const std::vector<std::string>& lines, const std::string& key) {
    for (const auto& line : lines)
        if (line.compare(0, key.size() + 1, key + "=") == 0) return line.substr(key.size() + 1);
    return "<absent>";
}

int count(const std::vector<std::string>& lines, const std::string& line) {
    int n = 0;
    for (const auto& l : lines) n += l == line;
    return n;
}

bool valid_utf8(const std::string& s) {
    for (std::size_t i = 0; i < s.size();) {
        const unsigned char c = static_cast<unsigned char>(s[i]);
        std::size_t n = c < 0x80 ? 1 : (c >> 5) == 6 ? 2 : (c >> 4) == 14 ? 3 : (c >> 3) == 30 ? 4 : 0;
        if (!n || i + n > s.size()) return false;
        for (std::size_t k = 1; k < n; ++k)
            if ((static_cast<unsigned char>(s[i + k]) & 0xC0) != 0x80) return false;
        i += n;
    }
    return true;
}

int failures = 0;
void check(bool ok, const std::string& what) {
    if (!ok) {
        ++failures;
        std::cerr << "FAIL " << what << '\n';
    }
}

}  // namespace

int main(int argc, char** argv) {
    if (argc == 4 && std::string(argv[1]) == "child") {
        out_path = argv[3];
        return child(argv[2]);
    }
    const std::string self = argv[0];
    auto run = [&](const std::string& which) {
        const std::string out = self + "." + which + ".out";
        std::remove(out.c_str());
        const int code = run_child(self, which, out);
        auto lines = lines_of(out);
        std::remove(out.c_str());
        check(code == 7, which + ": the child ends through the earlier handler (exit " + std::to_string(code) + ")");
        check(count(lines, "previous handler ran") == 1, which + ": the earlier terminate handler ran once");
        return lines;
    };

    auto lines = run("exception");
    check(count(lines, "report") == 1, "exception: one report");
    check(field(lines, "kind") == "exception", "exception: kind exception");
    const std::string value = field(lines, "value");
    check(value.find("runtime_error") != std::string::npos && value.size() > 23 &&
              value.compare(value.size() - 23, 23, ": forced crash from cpp") == 0,
          "exception: value is the type and what(), got " + value);
    check(field(lines, "program") == "hook-cpp", "exception: program as given");
    check(field(lines, "thread").empty(), "exception: no thread name");
#if defined(__cpp_lib_stacktrace) && !defined(ABSTRACTION_NO_STACKTRACE)
    check(field(lines, "stack").find("force_crash") != std::string::npos, "exception: the stack names force_crash");
    std::cout << "stack: std::stacktrace, " << field(lines, "stack_bytes") << " bytes\n";
#else
    check(field(lines, "stack_bytes") == "0", "exception: no std::stacktrace, empty stack");
    std::cout << "stack: empty (this standard library has no std::stacktrace)\n";
#endif

    lines = run("fatal");
    check(field(lines, "kind") == "fatal" && field(lines, "value") == "std::terminate called with no active exception",
          "fatal: kind fatal with the fixed text");

    lines = run("other");
    check(field(lines, "kind") == "exception" && field(lines, "value") == "an exception that is not a std::exception",
          "other: a non-std exception gives the fixed text");

    lines = run("long");
    const std::string long_value = field(lines, "value");
    const std::string long_program = field(lines, "program");
    check(long_value.size() <= 16384 && long_value.size() >= 16380 && valid_utf8(long_value),
          "long: value cut to 16384 bytes on a character boundary (" + std::to_string(long_value.size()) + ")");
    check(long_program == "p" + repeat(kE, 127), "long: program cut to 255 bytes on a character boundary");

    lines = run("twice");
    check(field(lines, "program") == "hook-cpp" && count(lines, "report") == 1,
          "twice: the later install names the program and the earlier handler stays the one before the hook");

    lines = run("fail");
    check(count(lines, "report") == 1, "fail: a failed report still ends through the earlier handler");

    lines = run("reentrant");
    check(count(lines, "report") == 1, "reentrant: terminate inside the report reports nothing more");

    if (failures) return 1;
    std::cout << "PASS crash hook: exception, fatal, non-std exception, length cuts, reinstall, failed and reentrant reports\n";
    return 0;
}

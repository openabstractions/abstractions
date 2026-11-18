// The C++ logging-adoption program for the cross-language runner.
//
//   logging_adoption_cpp write <endpoint>  start_logging "adopt-cpp" through the
//       runtime at <endpoint> (no server expectation), log one INFO record
//       "first record from cpp" with language=cpp, exit 0 after a clean drain
//   logging_adoption_cpp crash <endpoint>  start the same way, then throw
//       std::runtime_error("forced crash from cpp") from force_crash, uncaught
//
// A failed start prints the facade's resolution error and exits 3. The
// endpoint is explicit: the program never selects an installed runtime.
#include <abstraction/facade/logging_start.hpp>

#include <chrono>
#include <iostream>
#include <optional>
#include <stdexcept>
#include <string>

namespace f = abstraction::facade;

#if defined(_MSC_VER)
__declspec(noinline)
#else
__attribute__((noinline))
#endif
void force_crash() {
    throw std::runtime_error("forced crash from cpp");
}

int main(int argc, char** argv) {
    if (argc != 3 || (std::string(argv[1]) != "write" && std::string(argv[1]) != "crash")) {
        std::cerr << "usage: logging_adoption_cpp write|crash <endpoint>\n";
        return 2;
    }
    const std::string mode = argv[1];
    std::optional<f::StartedLogging> started;
    try {
        started.emplace(f::start_logging(f::ResolutionClient(argv[2]), "adopt-cpp"));
    } catch (const f::ResolutionError& e) {
        std::cerr << e.what() << '\n';
        return 3;
    }
    auto& log = *started;
    if (mode == "crash") force_crash();
    log.info("first record from cpp", {{"language", "cpp"}});
    const auto c = log.close(std::chrono::milliseconds(abstraction::logging::kDefaultWriteTimeoutMs));
    std::cout << "accepted " << c.accepted << " written " << c.written << " dropped " << c.dropped << " failed "
              << c.failed << " abandoned " << c.abandoned << '\n';
    return c.accepted > 0 && c.written == c.accepted && !c.dropped && !c.failed && !c.abandoned ? 0 : 1;
}

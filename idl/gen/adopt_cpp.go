package main

import (
	"fmt"
	"strings"
)

// The C++ adoption is one header in the facade's include tree,
// abstraction/facade/logging_start.hpp. It composes the facade's generic
// resolve_service, the logging package's AsyncHandler and the generated
// client and crash hook of the definition's adopted sink and crash service.
func init() {
	adoptEmitters["cpp"] = adoptEmitter{path: "cpp/include/abstraction/facade/logging_start.hpp", emit: cppAdopt}
}

func cppAdopt(def *Definition) (string, error) {
	sink, crash, report, err := adoptServices(def)
	if err != nil {
		return "", err
	}
	if len(sink.Methods) != 1 || !sink.Methods[0].Oneway || len(sink.Methods[0].Args) != 1 {
		return "", fmt.Errorf("the C++ adoption writes through a sink with one oneway method of one record")
	}
	ns := namespaceFor(def.Namespaces, "cpp")
	if ns == "" {
		return "", fmt.Errorf("the C++ adoption needs the definition's cpp namespace")
	}
	path := strings.ReplaceAll(ns, ".", "/")
	space := strings.ReplaceAll(ns, ".", "::")
	write := sink.Methods[0]
	// The crash method's result type, qualified when the definition declares it.
	result := cppReturn(def, report)
	if def.Struct(report.Result.Type) != nil || def.Enum(report.Result.Type) != nil {
		result = space + "::" + result
	}
	// Levels and crash timeouts are the definition's constants (M1), named as
	// rec.h declares them.
	if _, err := adoptConstants(def); err != nil {
		return "", err
	}
	c := func(name string) string { return space + "::" + cppConstant(name) }
	var b strings.Builder
	fmt.Fprintf(&b, `#pragma once
// One-line adoption (designs/0.9.0/logging.md L2, CONTRACT.md LOG-S17,
// LOG-S18): resolve %[1]s and %[2]s, queue records through an
// AsyncHandler and install the generated crash hook.
#include <abstraction/facade/resolution.hpp>
#include <%[3]s/async_handler.hpp>
#include <%[3]s/rec.h>

#include <chrono>
#include <cstdint>
#include <exception>
#include <map>
#include <memory>
#include <string>
#include <utility>

namespace abstraction::facade {

// The log start_logging returns. Records queue at once and reach the service
// from the handler's thread; destroying it delivers the queue within the
// close timeout.
class StartedLogging {
public:
    explicit StartedLogging(std::shared_ptr<%[4]s::AsyncHandler> handler) : handler_(std::move(handler)) {}
    StartedLogging(StartedLogging&&) noexcept = default;
    StartedLogging& operator=(StartedLogging&&) noexcept = default;
    StartedLogging(const StartedLogging&) = delete;
    StartedLogging& operator=(const StartedLogging&) = delete;
    ~StartedLogging() { close(std::chrono::milliseconds(%[4]s::kDefaultCloseTimeoutMs)); }

    // Queues one record at level (LOG-R3); debug, info, warn and error use the
    // definition's landmarks. Returns false when the queue dropped it.
    bool log(std::int64_t level, std::string message, std::map<std::string, std::string> attributes = {}) {
        return handler_ && handler_->log(level, std::move(message), std::move(attributes));
    }
    bool debug(std::string message, std::map<std::string, std::string> attributes = {}) { return log(%[13]s, std::move(message), std::move(attributes)); }
    bool info(std::string message, std::map<std::string, std::string> attributes = {}) { return log(%[14]s, std::move(message), std::move(attributes)); }
    bool warn(std::string message, std::map<std::string, std::string> attributes = {}) { return log(%[15]s, std::move(message), std::move(attributes)); }
    bool error(std::string message, std::map<std::string, std::string> attributes = {}) { return log(%[16]s, std::move(message), std::move(attributes)); }
    // The handler, for counts and full records.
    %[4]s::AsyncHandler& handler() { return *handler_; }
    // Stops accepting records and delivers the queue until timeout.
    %[4]s::HandlerCounts close(std::chrono::milliseconds timeout) {
        if (!handler_) return {};
        auto counts = handler_->close(timeout);
        handler_.reset();
        return counts;
    }

private:
    std::shared_ptr<%[4]s::AsyncHandler> handler_;
};

namespace detail {
// The sink binds with the default maximum frame, the most a service reads, so
// the transport refuses a larger record before sending it (LOG-S12).
inline %[4]s::AsyncHandler::Writer sink_writer(const ResolutionClient& resolver) {
    auto reference = resolver.bind_local(service_request<%[4]s::%[5]sService>({}, Scope::Local));
    auto transport = ipc::FrameTransport(reference.endpoint, resolver.timeout(), ipc::kDefaultMaxFrame)
        .with_cancellation(resolver.cancellation()).with_server_expectation(resolver.server());
    auto bound = std::make_shared<BoundService<%[4]s::%[5]sService, ipc::FrameTransport>>(
        std::move(reference), std::move(transport));
    return [bound](const %[4]s::%[6]s& record) { (*bound)->%[7]s(record); };
}
// Reports through the generated client after the records queued before the
// crash, waiting for them up to the definition's crash flush timeout.
template<class Client>
struct FlushFirst : %[4]s::%[9]s {
    std::weak_ptr<%[4]s::AsyncHandler> queued;
    std::shared_ptr<Client> client;
    %[17]s %[10]s(const %[4]s::%[11]s& crash) override {
        if (auto handler = queued.lock()) handler->flush(std::chrono::milliseconds(%[18]s));
        return (*client)->%[10]s(crash);
    }
};
}  // namespace detail

// Starts logging through resolver: resolves %[1]s, then %[2]s, and installs
// the crash hook that reports program's crash after the records queued
// before it. An unresolved sink throws the facade's ResolutionError
// (runtime_unavailable with no runtime) and installs nothing (LOG-S11). A
// runtime without %[2]s leaves the hook uninstalled and queues one warning
// naming the failure. Call it once per process.
inline StartedLogging start_logging(const ResolutionClient& resolver, std::string program) {
    auto writer = detail::sink_writer(resolver);
    %[4]s::AsyncOptions options;
    options.program = program;
    auto handler = std::make_shared<%[4]s::AsyncHandler>(
        std::move(writer), [resolver] { return detail::sink_writer(resolver); }, std::move(options));
    try {
        using Bound = BoundService<%[4]s::%[12]sService, ipc::FrameTransport>;
        auto reporter = std::make_shared<detail::FlushFirst<Bound>>();
        // Report waits at most the definition's crash report timeout.
        auto reference = resolver.bind_local(service_request<%[4]s::%[12]sService>({}, Scope::Local));
        auto transport = ipc::FrameTransport(reference.endpoint, static_cast<std::uint32_t>(%[19]s), ipc::kClientMaxFrame)
            .with_cancellation(resolver.cancellation()).with_server_expectation(resolver.server());
        reporter->client = std::make_shared<Bound>(std::move(reference), std::move(transport));
        reporter->queued = handler;
        %[4]s::install_crash_hook(std::move(reporter), program);
    } catch (const std::exception& e) {
        handler->log(%[15]s, "crash reports unavailable", {{"error", e.what()}});
    }
    return StartedLogging(std::move(handler));
}

// Starts logging through the installed runtime.
inline StartedLogging start_logging(std::string program) {
    return start_logging(ResolutionClient(), std::move(program));
}

}  // namespace abstraction::facade
`, sink.WireName, crash.WireName, path, space, sink.Name, write.Args[0].Type, cppMethod(write),
		"", crash.Name, cppMethod(report), report.Args[0].Type, crash.Name,
		c("level_debug"), c("level_info"), c("level_warn"), c("level_error"), result, c("crash_flush_timeout_ms"), c("crash_report_timeout_ms"))
	return b.String(), nil
}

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
// One-line adoption (designs/0.9.0/logging.md L2, CONTRACT.md LOG-S11,
// LOG-S17, LOG-S18): queue records through an AsyncHandler whose writer
// resolves %[1]s in the background, and install the generated crash hook
// over %[2]s. start_logging never waits and never throws for an absent
// runtime; StartedLogging::check waits for the binding within the caller's
// deadline and throws the resolution error.
#include <abstraction/facade/resolution.hpp>
#include <%[3]s/async_handler.hpp>
#include <%[3]s/rec.h>

#include <chrono>
#include <condition_variable>
#include <cstdint>
#include <exception>
#include <functional>
#include <map>
#include <memory>
#include <mutex>
#include <optional>
#include <stdexcept>
#include <string>
#include <thread>
#include <utility>

namespace abstraction::facade {

namespace detail {
// The sink binds with the default maximum frame, the most a service reads, so
// the transport refuses a larger record before sending it (LOG-S12).
inline %[4]s::AsyncHandler::Writer sink_writer(const ResolutionClient& resolver) {
    auto reference = resolver.bind_local(service_request<%[4]s::%[5]sService>({}, Scope::Local));
    // Each write is bounded by the write timeout; the resolution before it
    // takes the resolver's own limit.
    const auto write_limit = static_cast<std::uint32_t>(%[4]s::kDefaultWriteTimeoutMs);
    const auto limit = resolver.timeout() == ipc::kNoCallLimit || resolver.timeout() > write_limit ? write_limit : resolver.timeout();
    auto transport = ipc::FrameTransport(reference.endpoint, limit, ipc::kDefaultMaxFrame)
        .with_cancellation(resolver.cancellation()).with_server_expectation(resolver.server());
    auto bound = std::make_shared<BoundService<%[4]s::%[5]sService, ipc::FrameTransport>>(
        std::move(reference), std::move(transport));
    return [bound](const %[4]s::%[6]s& record) { (*bound)->%[7]s(record); };
}

// The binding of %[1]s that the handler's writer and StartedLogging::check
// share. Each resolution runs on a thread of its own without a limit of its
// own; callers wait for it within their deadline, and a caller that stops
// waiting leaves it running for the next binding (LOG-S11).
struct AdoptedBinding : std::enable_shared_from_this<AdoptedBinding> {
    using Deadline = std::optional<std::chrono::steady_clock::time_point>;

    explicit AdoptedBinding(ResolutionClient client) : resolver(std::move(client)) {}

    ResolutionClient resolver;
    // Runs once, after the first successful binding.
    std::function<void()> on_bound;

    // The bound writer, or the result of a resolution, joining the one in
    // progress. Throws the resolution error, or std::runtime_error when the
    // binding is still in progress at deadline.
    %[4]s::AsyncHandler::Writer bind(Deadline deadline) {
        std::unique_lock<std::mutex> lock(mutex_);
        if (writer_) return writer_;
        if (!flight_) {
            flight_ = true;
            std::thread([self = shared_from_this()] { self->resolve(); }).detach();
        }
        const auto target = finished_ + 1;
        const auto done = [&] { return finished_ >= target; };
        if (!deadline) {
            changed_.wait(lock, done);
        } else if (!changed_.wait_until(lock, *deadline, done)) {
            throw std::runtime_error("logging: binding still in progress");
        }
        if (writer_) return writer_;
        std::rethrow_exception(error_);
    }

    // Forgets the bound writer; the next delivery resolves again (LOG-S12).
    void forget() {
        std::lock_guard<std::mutex> lock(mutex_);
        if (!flight_) writer_ = nullptr;
    }

    // Whether the sink was ever bound.
    bool bound() {
        std::lock_guard<std::mutex> lock(mutex_);
        return ever_bound_;
    }

private:
    void resolve() {
        %[4]s::AsyncHandler::Writer bound;
        std::exception_ptr failure;
        try {
            bound = sink_writer(resolver);
        } catch (...) {
            failure = std::current_exception();
        }
        bool first = false;
        {
            std::lock_guard<std::mutex> lock(mutex_);
            flight_ = false;
            ++finished_;
            error_ = failure;
            if (bound) {
                writer_ = bound;
                first = !ever_bound_;
                ever_bound_ = true;
            }
        }
        changed_.notify_all();
        if (first && on_bound) on_bound();
    }

    std::mutex mutex_;
    std::condition_variable changed_;
    %[4]s::AsyncHandler::Writer writer_;
    bool flight_ = false;
    bool ever_bound_ = false;
    std::uint64_t finished_ = 0;
    std::exception_ptr error_;
};

// Reports through the generated client after the records queued before the
// crash, waiting for them up to the definition's crash flush timeout. The
// client resolves once, after the sink binds or at the first crash; a
// runtime without %[2]s queues one warning naming the failure.
template<class Client>
struct FlushFirst : %[4]s::%[9]s {
    explicit FlushFirst(ResolutionClient client) : resolver(std::move(client)) {}

    ResolutionClient resolver;
    std::weak_ptr<%[4]s::AsyncHandler> queued;

    // The crash client, or nullptr when the runtime does not offer it.
    std::shared_ptr<Client> bound() {
        std::lock_guard<std::mutex> lock(mutex_);
        if (!client_ && !refused_) {
            try {
                // Report waits at most the definition's crash report timeout.
                auto reference = resolver.bind_local(service_request<%[4]s::%[12]sService>({}, Scope::Local));
                auto transport = ipc::FrameTransport(reference.endpoint, static_cast<std::uint32_t>(%[19]s), ipc::kClientMaxFrame)
                    .with_cancellation(resolver.cancellation()).with_server_expectation(resolver.server());
                client_ = std::make_shared<Client>(std::move(reference), std::move(transport));
            } catch (const std::exception& e) {
                refused_ = true;
                if (auto handler = queued.lock()) handler->log(%[15]s, "crash reports unavailable", {{"error", e.what()}});
            }
        }
        return client_;
    }

    %[17]s %[10]s(const %[4]s::%[11]s& crash) override {
        if (auto handler = queued.lock()) handler->flush(std::chrono::milliseconds(%[18]s));
        auto client = bound();
        if (!client) throw std::runtime_error("logging: %[2]s not offered");
        return (*client)->%[10]s(crash);
    }

private:
    std::mutex mutex_;
    std::shared_ptr<Client> client_;
    bool refused_ = false;
};
}  // namespace detail

// The log start_logging returns. Records queue at once and reach the service
// from the handler's thread; destroying it closes it as close() does.
class StartedLogging {
public:
    explicit StartedLogging(std::shared_ptr<%[4]s::AsyncHandler> handler,
                            std::shared_ptr<detail::AdoptedBinding> binding = {})
        : handler_(std::move(handler)), binding_(std::move(binding)) {}
    StartedLogging(StartedLogging&&) noexcept = default;
    StartedLogging& operator=(StartedLogging&&) noexcept = default;
    StartedLogging(const StartedLogging&) = delete;
    StartedLogging& operator=(const StartedLogging&) = delete;
    ~StartedLogging() { close(); }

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
    // Waits until %[1]s is bound, until deadline or, without one, as long
    // as the runtime answers. Throws the facade's ResolutionError when the
    // sink cannot be resolved, or std::runtime_error when the binding is
    // still in progress at deadline.
    void check(std::optional<std::chrono::steady_clock::time_point> deadline = std::nullopt) {
        if (binding_) binding_->bind(deadline);
    }
    // Stops accepting records and delivers the queue. Without a timeout, a
    // sink that never bound waits for its first binding as long as the
    // runtime answers, then the queue drains for the close timeout. When the
    // binding fails, every queued record is counted failed and one stderr
    // line reports how many records were not delivered and why.
    %[4]s::HandlerCounts close() { return finish(std::nullopt); }
    // As close(), within timeout.
    %[4]s::HandlerCounts close(std::chrono::milliseconds timeout) {
        return finish(std::chrono::steady_clock::now() + timeout);
    }

private:
    %[4]s::HandlerCounts finish(detail::AdoptedBinding::Deadline deadline) {
        if (!handler_) return {};
        auto handler = std::move(handler_);
        handler_.reset();
        if (binding_ && !binding_->bound() && handler->counts().accepted > 0) {
            std::string failure;
            try {
                binding_->bind(deadline);
            } catch (const std::exception& e) {
                failure = e.what();
            } catch (...) {
                failure = "logging: binding failed";
            }
            if (!failure.empty()) {
                auto counts = handler->close(std::chrono::milliseconds(0));
                counts.failed += counts.abandoned + counts.queued;
                counts.abandoned = 0;
                counts.queued = 0;
                counts.last_error = failure;
                %[4]s::async_detail::report("abstraction.logging: " + std::to_string(counts.failed) +
                                                " records not delivered: " + failure);
                return counts;
            }
        }
        auto drain = std::chrono::milliseconds(%[4]s::kDefaultCloseTimeoutMs);
        if (deadline) {
            drain = std::chrono::duration_cast<std::chrono::milliseconds>(*deadline - std::chrono::steady_clock::now());
            if (drain.count() < 0) drain = std::chrono::milliseconds(0);
        }
        return handler->close(drain);
    }

    std::shared_ptr<%[4]s::AsyncHandler> handler_;
    std::shared_ptr<detail::AdoptedBinding> binding_;
};

// Starts logging through resolver and returns at once. The handler's writer
// resolves %[1]s in the background, waiting as long as the runtime
// answers, and the handler retries with backoff while it is absent. The crash
// hook installs now and reports program's crash after the records queued
// before it; %[2]s resolves after the sink binds or at the first crash,
// and a runtime without it queues one warning naming the failure. With no
// runtime nothing throws: check throws the facade's ResolutionError
// (LOG-S11). Call it once per process.
inline StartedLogging start_logging(const ResolutionClient& resolver, std::string program) {
    auto binding = std::make_shared<detail::AdoptedBinding>(resolver);
    %[4]s::AsyncHandler::Writer lazy = [binding](const %[4]s::%[6]s& record) { binding->bind(std::nullopt)(record); };
    %[4]s::AsyncOptions options;
    options.program = program;
    // The binding takes no time of its own; the sink's transport bounds each
    // write, so a slow first binding delivers the record once.
    options.write_timeout = std::chrono::milliseconds(0);
    auto handler = std::make_shared<%[4]s::AsyncHandler>(
        lazy, [binding, lazy] { binding->forget(); return lazy; }, std::move(options));
    using Bound = BoundService<%[4]s::%[12]sService, ipc::FrameTransport>;
    auto reporter = std::make_shared<detail::FlushFirst<Bound>>(resolver);
    reporter->queued = handler;
    binding->on_bound = [reporter] { reporter->bound(); };
    %[4]s::install_crash_hook(reporter, program);
    return StartedLogging(std::move(handler), std::move(binding));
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

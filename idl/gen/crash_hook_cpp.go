package main

import (
	"fmt"
	"strings"
)

// cppCrashHookIncludes are the standard headers the C++ crash hook uses. The
// definition's header carries them only when a service has a crash_hook
// method. <version> names __cpp_lib_stacktrace in C++17 too; <stacktrace>
// is included only where the library has it.
const cppCrashHookIncludes = `#include <cstdlib>
#include <exception>
#include <memory>
#include <mutex>
#include <typeinfo>
#if defined(__has_include)
#if __has_include(<version>)
#include <version>
#endif
#endif
#if defined(__cpp_lib_stacktrace) && !defined(ABSTRACTION_NO_STACKTRACE)
#include <stacktrace>
#endif
`

// hasCrashHook reports whether any service of s has a crash_hook method.
func hasCrashHook(s *Definition) bool {
	for _, svc := range s.Services {
		if _, ok := crashHookMethod(svc); ok {
			return true
		}
	}
	return false
}

// cppCrashHook emits install_crash_hook beside the service's generated client.
// It sets std::set_terminate and keeps the handler it replaces. The handler
// reads std::current_exception (kind exception, the type name and what() of a
// std::exception, a fixed text otherwise; kind fatal when no exception is
// active), takes std::stacktrace::current() where the standard library has it
// and an empty stack otherwise, cuts each text to its declared length on a
// UTF-8 character boundary, reports once through the reporter it was given,
// catching everything, and then calls the replaced handler, else std::abort.
// A second terminate on the reporting thread skips the report; another
// thread waits until the first report returns.
func cppCrashHook(b *strings.Builder, s *Definition, svc Service) {
	m, ok := crashHookMethod(svc)
	if !ok {
		return
	}
	h, err := crashHookOf(s, m)
	if err != nil {
		return
	}
	field := func(f Field) string { return f.Ident("cpp") }
	fmt.Fprintf(b, `namespace detail {
struct CrashHookState {
    std::mutex mutex;
    std::shared_ptr<%[3]s> reporter;
    std::string program;
    std::terminate_handler previous = nullptr;
    bool reported = false;
};
// The state outlives static destruction: terminate can run after it.
inline CrashHookState& crash_hook_state() { static CrashHookState* s = new CrashHookState(); return *s; }
inline thread_local bool crash_hook_active = false;
// crash_cut keeps at most max bytes of s, cut on a UTF-8 character boundary.
inline std::string crash_cut(std::string s, std::size_t max) {
    if (s.size() <= max) return s;
    while (max > 0 && (static_cast<unsigned char>(s[max]) & 0xC0) == 0x80) --max;
    s.resize(max);
    return s;
}
inline std::string crash_stack() {
#if defined(__cpp_lib_stacktrace) && !defined(ABSTRACTION_NO_STACKTRACE)
    try { return std::to_string(std::stacktrace::current(1)); } catch (...) { return std::string(); }
#else
    return std::string();
#endif
}
inline %[4]s crash_record(const std::string& program) {
    %[4]s c;
    c.%[5]s = "fatal";
    c.%[6]s = "std::terminate called with no active exception";
    if (std::exception_ptr e = std::current_exception()) {
        c.%[5]s = "exception";
        try {
            std::rethrow_exception(e);
        } catch (const std::exception& x) {
            c.%[6]s = std::string(typeid(x).name()) + ": " + x.what();
        } catch (...) {
            c.%[6]s = "an exception that is not a std::exception";
        }
    }
    c.%[6]s = crash_cut(std::move(c.%[6]s), %[7]d);
    c.%[8]s = crash_cut(crash_stack(), %[9]d);
    c.%[10]s = crash_cut(program, %[11]d);
    return c;
}
[[noreturn]] inline void crash_on_terminate() noexcept {
    CrashHookState& s = crash_hook_state();
    if (!crash_hook_active) {
        crash_hook_active = true;
        try {
            std::lock_guard<std::mutex> lock(s.mutex);
            if (!s.reported && s.reporter) {
                s.reported = true;
                s.reporter->%[12]s(crash_record(s.program));
            }
        } catch (...) {
        }
    }
    if (s.previous) s.previous();
    std::abort();
}
}  // namespace detail
// install_crash_hook makes std::terminate report the crash through reporter as
// one %[1]s %[2]s: kind exception with the exception's type and what(),
// or kind fatal when no exception is active, with the stack where the standard
// library has std::stacktrace (C++23; define ABSTRACTION_NO_STACKTRACE to leave
// it out) and an empty stack otherwise, and program as given. Each text is cut
// to its declared length on a character boundary. The report is synchronous
// and its failure is ignored; the handler std::terminate had before then runs,
// else std::abort. A later call replaces reporter and program. Some standard
// libraries (MSVC) keep the terminate handler per thread: there the hook covers
// the thread that installed it.
inline void install_crash_hook(std::shared_ptr<%[3]s> reporter, std::string program) {
    auto& s = detail::crash_hook_state();
    std::lock_guard<std::mutex> lock(s.mutex);
    s.reporter = std::move(reporter);
    s.program = std::move(program);
    const std::terminate_handler before = std::set_terminate(&detail::crash_on_terminate);
    if (before != &detail::crash_on_terminate) s.previous = before;
}
`, svc.WireName, m.Name, svc.Name, h.Struct,
		field(h.Kind), field(h.Value), h.Max["value"], field(h.Stack), h.Max["stack"], field(h.Program), h.Max["program"],
		cppMethod(m))
}

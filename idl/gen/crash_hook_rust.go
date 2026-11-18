package main

import (
	"fmt"
	"strings"
)

// rsCrashHook emits install_crash_hook on the generated Rust client of a
// service with a crash_hook method (crash_hook.go). Rust raises a panic
// through the process's panic hook, so the generated method chains that hook:
// it reports kind panic, the payload's text, the forced backtrace, the
// thread's name and the program's own name through the client from a
// reporting thread, waits for the reply up to the definition's
// crash_report_timeout_ms, ignores its outcome and then runs the hook it
// replaced, so the process ends as Rust would end it. A thread-local flag
// skips the report when the hook runs again on a thread that is already
// reporting, the reporting thread included.
// rsCrashReportTimeout is the constant bounding how long a hook waits for the
// report's reply (ruling 2026-11-23 logging adoption, M1).
const rsCrashReportTimeout = "crash_report_timeout_ms"

func rsCrashHook(b *strings.Builder, s *Definition, svc Service) {
	m, ok := crashHookMethod(svc)
	if !ok || s.NoIPC {
		return
	}
	h, err := crashHookOf(s, m)
	if err != nil {
		return
	}
	for _, f := range []Field{h.Kind, h.Stack, h.Value, h.Thread, h.Program} {
		if rsType(s, f) != "::std::string::String" {
			return
		}
	}
	timeout := ""
	for _, c := range s.Consts {
		if c.Name == rsCrashReportTimeout && len(c.Ints) == 1 {
			timeout = screamingName(c.Name)
		}
	}
	if timeout == "" {
		fmt.Fprintf(b, "\n::core::compile_error!(%q);\n", "crash_hook needs the integer constant "+rsCrashReportTimeout)
		return
	}
	// The hook reports the crash as it happens: an optional field such as
	// time stays absent (crashOptionalRoles).
	rest := ""
	if st := s.Struct(h.Struct); st != nil && len(st.Fields) > len(crashRoles) {
		rest = "\n                    ..Default::default()"
	}
	fmt.Fprintf(b, `
impl<T: FrameTransport + ::std::marker::Send + ::std::marker::Sync + 'static> %[1]sClient<T> {
    /// Installs this process's panic hook over %[2]s %[3]s. On a panic the
    /// hook reports kind panic, the payload's text, the forced backtrace, the
    /// thread's name and `+"`program`"+`, each cut to its declared length on a
    /// character boundary. It waits for the reply up to %[15]s
    /// milliseconds, ignores its outcome and then runs the hook it replaced, so
    /// the process ends as it would have. A panic on a thread whose hook is
    /// already reporting skips the report.
    pub fn install_crash_hook(self, program: &str) {
        fn cut(mut text: ::std::string::String, max: usize) -> ::std::string::String {
            if text.len() > max {
                let mut end = max;
                while !text.is_char_boundary(end) {
                    end -= 1;
                }
                text.truncate(end);
            }
            text
        }
        ::std::thread_local! {
            static REPORTING: ::std::cell::Cell<bool> = const { ::std::cell::Cell::new(false) };
        }
        let program = cut(program.into(), %[4]d);
        let client = ::std::sync::Arc::new(self);
        let previous = ::std::panic::take_hook();
        ::std::panic::set_hook(::std::boxed::Box::new(move |info| {
            if matches!(REPORTING.try_with(|reporting| reporting.replace(true)), Ok(false)) {
                let payload = info.payload();
                let value = if let Some(text) = payload.downcast_ref::<&str>() {
                    (*text).to_owned()
                } else if let Some(text) = payload.downcast_ref::<::std::string::String>() {
                    text.clone()
                } else {
                    "Box<dyn Any>".to_owned()
                };
                let crash = %[5]s {
                    %[6]s: "panic".into(),
                    %[7]s: cut(::std::backtrace::Backtrace::force_capture().to_string(), %[8]d),
                    %[9]s: cut(value, %[10]d),
                    %[11]s: cut(::std::thread::current().name().unwrap_or_default().to_owned(), %[12]d),
                    %[13]s: program.clone(),%[16]s
                };
                let reporter = ::std::sync::Arc::clone(&client);
                let (done, reported) = ::std::sync::mpsc::channel::<()>();
                let spawned = ::std::thread::Builder::new().name("abstraction.logging crash report".into()).spawn(move || {
                    let _ = REPORTING.try_with(|reporting| reporting.set(true));
                    let _ = reporter.%[14]s(crash);
                    let _ = done.send(());
                });
                if spawned.is_ok() {
                    let _ = reported.recv_timeout(::std::time::Duration::from_millis(%[15]s as u64));
                }
                let _ = REPORTING.try_with(|reporting| reporting.set(false));
            }
            previous(info);
        }));
    }
}
`, svc.Name, svc.WireName, m.Name, h.Max["program"], h.Struct,
		h.Kind.Ident("rust"), h.Stack.Ident("rust"), h.Max["stack"],
		h.Value.Ident("rust"), h.Max["value"], h.Thread.Ident("rust"), h.Max["thread"],
		h.Program.Ident("rust"), rustIdent(m.Name), timeout, rest)
}

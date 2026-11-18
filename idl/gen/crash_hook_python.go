package main

import (
	"fmt"
	"strings"
)

// pyCrashHook emits install_crash_hook, a module-level function beside the
// generated client of a service with a crash_hook method (crash_hook.go). It
// chains sys.excepthook and threading.excepthook. On an exception other than
// KeyboardInterrupt or SystemExit it reports one record through the client's
// generated method, synchronously, ignoring any failure, and then calls the
// hook installed before it, so the interpreter prints the traceback and ends
// as it would have. faulthandler writes a fatal error's stack to a file
// descriptor from a signal handler, where no Python code runs, and has no
// part here.
// pyCrashHookImports are the standard modules install_crash_hook imports
// inside its body: the interpreter's hooks and the traceback text.
func pyCrashHookImports(s *Definition) []string {
	if s.NoIPC {
		return nil
	}
	for _, svc := range s.Services {
		if _, ok := crashHookMethod(svc); ok {
			return []string{"sys", "threading", "traceback"}
		}
	}
	return nil
}

func pyCrashHook(b *strings.Builder, s *Definition, svc Service) {
	m, ok := crashHookMethod(svc)
	if !ok {
		return
	}
	h, err := crashHookOf(s, m)
	if err != nil {
		return
	}
	fmt.Fprintf(b, `

def install_crash_hook(client, program=""):
    """Report this process's uncaught exceptions through client, a
    %[1]sClient of %[2]s, then run the hooks installed before.

    Chains sys.excepthook and threading.excepthook. KeyboardInterrupt and
    SystemExit pass straight to the earlier hook. Each report is one %[3]s:
    kind exception, the traceback text, the exception's type and message, the
    thread's name for an exception in a thread, and program, the name the
    process gives itself. Each text is cut to its declared length on a
    character boundary. The call is synchronous and a failed report is
    ignored. The service builds the record."""
    if not callable(getattr(client, %[4]q, None)):
        raise TypeError("client must provide %[4]s(crash)")
    if not isinstance(program, str):
        raise TypeError("program must be a str")
    import sys
    import threading
    import traceback

    def cut(text, limit):
        return text.encode("utf-8", "replace")[:limit].decode("utf-8", "ignore")

    def report(kind, value, tb, thread):
        if kind is None or issubclass(kind, (KeyboardInterrupt, SystemExit)):
            return
        try:
            stack = "".join(traceback.format_exception(kind, value, tb))
            name = getattr(kind, "__qualname__", "") or getattr(kind, "__name__", "exception")
            module = getattr(kind, "__module__", "")
            if module not in ("builtins", "__main__", "", None):
                name = module + "." + name
            try:
                message = str(value)
            except BaseException:
                message = ""
            client.%[4]s(%[3]s(%[5]s="exception", %[6]s=cut(stack, %[7]d),
                %[8]s=cut(name + ": " + message if message else name, %[9]d),
                %[10]s=cut(thread, %[11]d), %[12]s=cut(program, %[13]d)))
        except BaseException:
            # The process is ending; a report that cannot be made changes nothing.
            pass

    earlier = sys.excepthook
    earlier_thread = threading.excepthook

    def excepthook(kind, value, tb):
        report(kind, value, tb, "")
        earlier(kind, value, tb)

    def thread_excepthook(args):
        report(args.exc_type, args.exc_value, args.exc_traceback, getattr(args.thread, "name", "") or "")
        earlier_thread(args)

    sys.excepthook = excepthook
    threading.excepthook = thread_excepthook
`, pascalCase(svc.Name), svc.WireName, pyClass(s, h.Struct), pyMethodName(m),
		h.Kind.Ident("python"), h.Stack.Ident("python"), h.Max["stack"],
		h.Value.Ident("python"), h.Max["value"], h.Thread.Ident("python"), h.Max["thread"],
		h.Program.Ident("python"), h.Max["program"])
}

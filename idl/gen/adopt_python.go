package main

import "fmt"

// The Python one-line adoption is a module beside the generated package and
// its handler: py/abstraction/logging/adopt.py under the logging layer's root.
// It reaches the generated clients and install_crash_hook by relative import,
// the facade by lazy import, and attaches the package's ServiceHandler.
func init() {
	adoptEmitters["python"] = adoptEmitter{path: "py/abstraction/logging/adopt.py", emit: pyAdopt}
}

func pyAdopt(def *Definition) (string, error) {
	sink, crash, report, err := adoptServices(def)
	if err != nil {
		return "", err
	}
	sinkWrite := ""
	for _, m := range sink.Methods {
		if m.Oneway && len(m.Args) == 1 {
			sinkWrite = pyMethodName(m)
		}
	}
	if _, err := adoptConstants(def); err != nil {
		return "", err
	}
	if sinkWrite != "write" {
		return "", fmt.Errorf("the adopted sink %s needs one one-way method Write(record), which ServiceHandler calls", sink.Name)
	}
	return fmt.Sprintf(`"""One-line adoption of %[1]s with a crash hook on %[2]s
[LOG-S11, LOG-S17, LOG-S18].

    import logging
    from abstraction.logging.adopt import start

    start("my-app")
    logging.getLogger("my-app").info("worker started")

start resolves the sink through the facade now and attaches a ServiceHandler
to the root logger. It then installs install_crash_hook over %[2]s, which
reports an uncaught exception and lets the process end as Python would. The
handler closes at exit, delivering the records it still queues.

With no runtime, start raises the facade's ResolutionError and installs
nothing [LOG-S11]. A runtime that offers no crash service keeps the handler:
one WARNING record names the refusal and crashes are not reported.
"""
import atexit
import logging

from . import %[5]s

SINK_CONTRACT = %[1]q
CRASH_CONTRACT = %[2]q
# The crash report waits this many seconds for the records the handler queues.
CRASH_FLUSH_TIMEOUT = %[5]s / 1000


def start(program, *, machine=None, level=logging.INFO):
    """Send this program's records to %[1]s and report its crash.

    program is the name the process gives itself, a claim. machine is an
    abstraction.facade.client.Machine; the default selects and verifies the
    installed runtime at each resolution. The root logger's level drops to
    level when the root has no handlers of its own. Returns the
    ServiceHandler; it closes at exit."""
    if not isinstance(program, str):
        raise TypeError("program must be a str")
    from abstraction.facade import Scope
    from abstraction.facade.client import ResolutionError
    from . import %[3]sClient, %[4]sClient, install_crash_hook
    from .handler import ServiceHandler

    if machine is None:
        from abstraction.facade.client import Machine as machine_of
    else:
        def machine_of():
            return machine

    def resolve(contract):
        return machine_of().resolve_service(contract, scope=Scope.LOCAL)

    def sink():
        return %[3]sClient(resolve(SINK_CONTRACT))

    bound = sink()
    try:
        reporter, refusal = %[4]sClient(resolve(CRASH_CONTRACT)), None
    except ResolutionError as error:
        reporter, refusal = None, error
    handler = ServiceHandler(bound, program=program, rebind=sink)
    root = logging.getLogger()
    if not root.handlers and root.level > level:
        root.setLevel(level)
    root.addHandler(handler)

    def close():
        root.removeHandler(handler)
        handler.close()

    atexit.register(close)
    if reporter is None:
        logging.getLogger("abstraction.logging").warning(
            "%%s not offered (%%s); crashes are not reported", CRASH_CONTRACT, refusal.status)
        return handler

    class Flushed:
        """Delivers the queued records before the crash report."""

        def %[6]s(self, crash):
            handler.flush(CRASH_FLUSH_TIMEOUT)
            return reporter.%[6]s(crash)

    install_crash_hook(Flushed(), program)
    return handler
`, sink.WireName, crash.WireName, pascalCase(sink.Name), pascalCase(crash.Name), upper("crash_flush_timeout_ms"), pyMethodName(report)), nil
}

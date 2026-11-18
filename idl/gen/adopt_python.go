package main

import (
	"fmt"
	"strings"
)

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
	return strings.NewReplacer(
		"{{SINK}}", fmt.Sprintf("%q", sink.WireName),
		"{{CRASH}}", fmt.Sprintf("%q", crash.WireName),
		"{{sink}}", sink.WireName,
		"{{crash}}", crash.WireName,
		"{{SinkClient}}", pascalCase(sink.Name)+"Client",
		"{{CrashClient}}", pascalCase(crash.Name)+"Client",
		"{{FLUSH}}", upper("crash_flush_timeout_ms"),
		"{{report}}", pyMethodName(report),
	).Replace(pyAdoptTemplate), nil
}

const pyAdoptTemplate = `"""One-line adoption of {{sink}} with a crash hook on {{crash}}
[LOG-S11, LOG-S17, LOG-S18].

    import logging
    from abstraction.logging.adopt import start

    start("my-app")
    logging.getLogger("my-app").info("worker started")

start returns at once. It attaches an AdoptedHandler to the root logger and
installs install_crash_hook, which reports an uncaught exception over
{{crash}} and lets the process end as Python would. Records queue from
the first one; a background thread resolves the sink through the facade,
waiting as long as the runtime answers, and the handler retries with backoff
while the service is absent [LOG-S11, LOG-S12].

start never waits and never raises for an absent runtime. check(timeout=None)
waits for the binding within the caller's timeout and raises the facade's
ResolutionError when the sink cannot be resolved. The handler closes at exit:
a sink that never bound waits for its first binding while the runtime
answers, and the records that were not delivered are counted failed and
reported on stderr.

The crash service resolves after the sink binds, or when a crash is reported.
A runtime that offers no crash service keeps the handler: one WARNING record
names the refusal and crashes are not reported.
"""
import atexit
import logging
import threading
import time

from . import {{FLUSH}}
from .handler import DEFAULT_CLOSE_TIMEOUT, DEFAULT_WRITE_TIMEOUT, DeliveryTimeout, ServiceHandler, _report

SINK_CONTRACT = {{SINK}}
CRASH_CONTRACT = {{CRASH}}
# The crash report waits this many seconds for the records the handler queues.
CRASH_FLUSH_TIMEOUT = {{FLUSH}} / 1000


class _Flight:
    """One resolution of the sink: done is set when it returns."""

    def __init__(self):
        self.done = threading.Event()
        self.client = None
        self.error = None


class _Lazy:
    """The sink ServiceHandler delivers to. It waits for the binding with no
    limit of its own, then bounds only the write by DEFAULT_WRITE_TIMEOUT on a
    thread of its own, so a slow first binding delivers the record once."""

    def __init__(self, owner):
        self._owner = owner
        self._cond = threading.Condition()
        self._calls = []
        self._pending = None
        threading.Thread(target=self._loop, name="abstraction.logging writer", daemon=True).start()

    def _loop(self):
        while True:
            with self._cond:
                while not self._calls:
                    self._cond.wait()
                call = self._calls.pop(0)
            try:
                call["result"] = call["client"].write(call["record"])
            except BaseException as error:
                call["error"] = error
            call["done"].set()

    def _wait(self, call):
        if not call["done"].wait(DEFAULT_WRITE_TIMEOUT):
            self._pending = call
            raise DeliveryTimeout("abstraction.logging: delivery exceeded its write timeout (%gs)" % DEFAULT_WRITE_TIMEOUT)
        if "error" in call:
            raise call["error"]
        return call.get("result")

    def write(self, record):
        client = self._owner._bind(None)
        if self._pending is not None:
            pending, self._pending = self._pending, None
            if not pending["done"].wait(DEFAULT_WRITE_TIMEOUT):
                self._pending = pending
                raise DeliveryTimeout("abstraction.logging: delivery exceeded its write timeout: "
                                      "an earlier delivery has not returned")
        call = {"client": client, "record": record, "done": threading.Event()}
        with self._cond:
            self._calls.append(call)
            self._cond.notify()
        return self._wait(call)


class AdoptedHandler(ServiceHandler):
    """The ServiceHandler start attaches. It binds {{sink}} in the
    background; check waits for that binding and close reports the records
    that were not delivered."""

    def __init__(self, resolve, *, program="", on_bound=None):
        self._resolve_sink = resolve
        self._on_bound = on_bound
        self._lock = threading.Lock()
        self._flight = None
        self._client = None
        self._ever_bound = False
        self._closing = None
        self._closed_counts = None
        lazy = _Lazy(self)

        def rebind():
            self._forget()
            return lazy
        super().__init__(lazy, program=program, rebind=rebind, write_timeout=None)

    def _forget(self):
        with self._lock:
            if self._flight is None:
                self._client = None

    def _bind(self, timeout):
        """The bound client, or the result of a resolution, joining the one in
        progress. The resolution runs on its own thread without a limit of its
        own; the caller waits for it up to timeout seconds (None: as long as
        the runtime answers)."""
        with self._lock:
            if self._client is not None:
                return self._client
            flight, first = self._flight, self._flight is None
            if first:
                flight = self._flight = _Flight()
        if first:
            threading.Thread(target=self._resolve, args=(flight,), name="abstraction.logging binding",
                             daemon=True).start()
        if not flight.done.wait(timeout):
            raise TimeoutError("abstraction.logging: binding still in progress")
        if flight.error is not None:
            raise flight.error
        return flight.client

    def _resolve(self, flight):
        try:
            flight.client = self._resolve_sink()
        except Exception as error:
            flight.error = error
        with self._lock:
            self._flight = None
            first = flight.error is None and not self._ever_bound
            if flight.error is None:
                self._client = flight.client
                self._ever_bound = True
        flight.done.set()
        if first and self._on_bound is not None:
            self._on_bound()

    def check(self, timeout=None):
        """Wait until {{sink}} is bound, for up to timeout seconds (None:
        as long as the runtime answers). Raises the resolution error, or
        TimeoutError when the binding is still in progress at the timeout."""
        self._bind(timeout)

    def close(self, timeout=None):
        """Stop accepting records and deliver the queue. Returns the counts.

        timeout is the caller's limit in seconds. Without one, a sink that
        never bound waits for its first binding as long as the runtime
        answers, then the queue drains for DEFAULT_CLOSE_TIMEOUT. When the
        binding fails, every queued record is counted failed and one stderr
        line reports how many records were not delivered and why. A second
        close waits for the first and returns its counts."""
        with self._lock:
            earlier = self._closing
            if earlier is None:
                self._closing = threading.Event()
        if earlier is not None:
            earlier.wait(timeout)
            return self._closed_counts if self._closed_counts is not None else self.counts()
        limit = None if timeout is None else time.monotonic() + timeout
        try:
            if not self._ever_bound and self.counts().accepted > 0:
                try:
                    self._bind(timeout)
                except Exception as error:
                    counts = super().close(0)
                    counts = counts._replace(failed=counts.failed + counts.abandoned, abandoned=0,
                                             last_error=repr(error))
                    _report("abstraction.logging: %d records not delivered: %s" % (counts.failed, error))
                    self._closed_counts = counts
                    return counts
            drain = DEFAULT_CLOSE_TIMEOUT if limit is None else max(0, limit - time.monotonic())
            self._closed_counts = super().close(drain)
            return self._closed_counts
        finally:
            self._closing.set()


def start(program, *, machine=None, level=logging.INFO):
    """Send this program's records to {{sink}} and report its crash.

    program is the name the process gives itself, a claim. machine is an
    abstraction.facade.client.Machine; the default selects and verifies the
    installed runtime at each resolution. The root logger's level drops to
    level when the root has no handlers of its own. Returns the
    AdoptedHandler at once; it closes at exit."""
    if not isinstance(program, str):
        raise TypeError("program must be a str")
    from abstraction.facade import Scope
    from abstraction.facade.client import ResolutionError
    from . import {{SinkClient}}, {{CrashClient}}, install_crash_hook

    if machine is None:
        from abstraction.facade.client import Machine as machine_of
    else:
        def machine_of():
            return machine

    def resolve(contract):
        return machine_of().resolve_service(contract, scope=Scope.LOCAL)

    crash = {"reporter": None, "refused": False}
    crash_lock = threading.Lock()

    def reporter():
        """The crash client, resolved once; None when the runtime refuses it."""
        with crash_lock:
            if crash["reporter"] is None and not crash["refused"]:
                try:
                    crash["reporter"] = {{CrashClient}}(resolve(CRASH_CONTRACT))
                except ResolutionError as error:
                    crash["refused"] = True
                    logging.getLogger("abstraction.logging").warning(
                        "%s not offered (%s); crashes are not reported", CRASH_CONTRACT, error.status)
            return crash["reporter"]

    handler = AdoptedHandler(lambda: {{SinkClient}}(resolve(SINK_CONTRACT)), program=program, on_bound=reporter)
    root = logging.getLogger()
    if not root.handlers and root.level > level:
        root.setLevel(level)
    root.addHandler(handler)

    def close():
        root.removeHandler(handler)
        handler.close()

    atexit.register(close)

    class Flushed:
        """Delivers the queued records before the crash report."""

        def {{report}}(self, crash_record):
            handler.flush(CRASH_FLUSH_TIMEOUT)
            bound = reporter()
            if bound is None:
                return None
            return bound.{{report}}(crash_record)

    install_crash_hook(Flushed(), program)
    return handler
`

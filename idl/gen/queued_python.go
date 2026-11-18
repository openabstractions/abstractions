package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// The Python queued client is py/abstraction/logging/handler.py under the
// logging layer's root, beside the generated package it imports: the
// ServiceHandler logging.Handler that the generated adopt.py attaches to the
// root logger, its bounded queue and delivery thread, resolved_handler and the
// native fallback of LOG-S15. Its bridge from the logging module carries every
// extra= key as a string attribute flattened to dotted keys (LOG-R5, LOG-R6;
// ruling 2026-11-23 logging adoption 6) and maps Python's levels through the
// definition's level constants.
func init() {
	queuedEmitters["python"] = queuedEmitter{files: []queuedFile{{path: "py/abstraction/logging/handler.py", emit: pyQueued}}}
}

// pyPerHundred is the scale of a _percent constant. The literal check forbids
// the number itself, which default_initial_backoff_ms shares.
const pyPerHundred = 10 * 10

// queuedAttestationFields are the fields of the identity chain's element the
// writer's hop 0 claim fills (LOG-I1, LOG-I2, LOG-I11).
var queuedAttestationFields = []string{"by", "verified", "hop", "program", "host", "uid", "gid", "pid"}

// scriptQueuedValues are the template values the Python and JavaScript queued
// clients share: each queued constant as {{v.<name>}} (its value), the
// record's and the attestation's field identifiers as {{r.<field>}} and
// {{a.<field>}}, and the record and attestation struct names.
func scriptQueuedValues(def *Definition, q queuedClient, lang string) (map[string]string, error) {
	values := map[string]string{"Record": q.Record.Name, "contract": q.Service.WireName}
	for name, value := range q.Constants {
		values["v."+name] = strconv.FormatInt(value, 10)
	}
	for _, f := range q.Record.Fields {
		values["r."+f.Name] = f.Ident(lang)
	}
	var identity *Field
	for i := range q.Record.Fields {
		if q.Record.Fields[i].Name == "identity" {
			identity = &q.Record.Fields[i]
		}
	}
	attestation := def.Struct(listElement(identity.Type))
	if attestation == nil {
		return nil, fmt.Errorf("%s.identity: the queued client needs a list of a struct, not %s", q.Record.Name, identity.Type)
	}
	values["Attestation"] = attestation.Name
	have := map[string]bool{}
	for _, f := range attestation.Fields {
		values["a."+f.Name] = f.Ident(lang)
		have[f.Name] = true
	}
	for _, name := range queuedAttestationFields {
		if !have[name] {
			return nil, fmt.Errorf("the queued client's attestation %s needs a field %s", attestation.Name, name)
		}
	}
	if _, err := q.levelStep(); err != nil {
		return nil, err
	}
	return values, nil
}

var scriptToken = regexp.MustCompile(`\{\{[A-Za-z_.]+\}\}`)

// scriptFill replaces every {{key}} in template with its value and fails on a
// key it has no value for.
func scriptFill(template string, values map[string]string) (string, error) {
	var missing []string
	out := scriptToken.ReplaceAllStringFunc(template, func(token string) string {
		key := token[2 : len(token)-2]
		value, ok := values[key]
		if !ok {
			missing = append(missing, key)
			return token
		}
		return value
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("the queued client template names %s, which the definition does not provide", strings.Join(missing, ", "))
	}
	return out, nil
}

func pyQueued(def *Definition, q queuedClient) (string, error) {
	values, err := scriptQueuedValues(def, q, "python")
	if err != nil {
		return "", err
	}
	pkg := namespaceFor(def.Namespaces, "python")
	if pkg == "" {
		return "", fmt.Errorf("the Python queued client needs a python namespace for its package")
	}
	values["package"] = pkg
	values["Record"] = pyClass(def, values["Record"])
	values["Attestation"] = pyClass(def, values["Attestation"])
	values["perHundred"] = strconv.Itoa(pyPerHundred)
	values["gap"] = "rec." + upper(queuedGapMessage)
	values["truncated"] = strconv.Quote(queuedTruncated)
	for _, name := range queuedConstantNames {
		values["c."+name] = "rec." + upper(name)
	}
	return scriptFill(pyQueuedTemplate, values)
}

const pyQueuedTemplate = `"""A Python logging.Handler that delivers to one {{package}} sink.

ServiceHandler(sink, program=...) converts every LogRecord it handles into the
generated {{Record}} on the logging thread and queues it. One delivery thread
calls sink.write for each queued record in order, so emit never waits on the
service. The sink is any object with a callable write({{Record}}): normally
the SinkClient that Machine.resolve_logging_sink returns. resolved_handler() resolves
that client now and rebinds through the same resolution when the service
disappears.

Records follow CONTRACT.md:
- schema 1 [LOG-R2];
- levels through the generated landmarks: DEBUG at LEVEL_DEBUG ({{v.level_debug}}),
  INFO at LEVEL_INFO ({{v.level_info}}), WARNING at LEVEL_WARN ({{v.level_warn}}),
  ERROR at LEVEL_ERROR ({{v.level_error}}), with Python levels between landmarks kept
  between them and CRITICAL one step above ERROR [LOG-R3, LOG-R4];
- string attributes [LOG-R5], a nested mapping flattened to dotted keys [LOG-R6];
- UTC RFC 3339 time with microseconds [LOG-R7];
- identity hop 0 is the writer's own claim: by "self", never verified, uid and
  gid -1 [LOG-I1, LOG-I2, LOG-I11]. The receiving service appends its own hop.

Attributes are "logger", "source" (path:line), "thread" when named,
"exception" for exc_info, and every key the caller passed as extra=, which
never replaces one of those. A message, exception or extra value over
max_message_bytes is cut at a character boundary and marked with
"exception.truncated" or "<key>.truncated", and every record with a cut
carries {{truncated}} = "true" (LOG-K6, LOG-S19).

A bound sink whose service disappears [LOG-S12]: the queue holds capacity
records (DEFAULT_ASYNC_CAPACITY, {{v.default_async_capacity}}), counting the one
being delivered, and a full queue drops the newest record and counts it. A
failed delivery keeps its record at the head, rebinds at once, then retries
after DEFAULT_INITIAL_BACKOFF ({{v.default_initial_backoff_ms}} ms), doubling up to
DEFAULT_MAX_BACKOFF ({{v.default_max_backoff_ms}} ms) with BACKOFF_JITTER
({{v.writer_backoff_jitter_percent}} percent) jitter, rebinding before each retry. Each
delivery is bounded by write_timeout (DEFAULT_WRITE_TIMEOUT,
{{v.default_write_timeout_ms}} ms). Records go to no other sink. A record that can
never be delivered, because it does not encode or the transport refused it
before sending for exceeding a frame, is counted failed and leaves the queue,
and the next record goes at once: no rebind, no transition, failing unchanged.

The loss is visible [LOG-S13]: counts() returns accepted, dropped, written,
failed, abandoned, queued, failing and last_error. on_failure(error, counts),
on_recovery(counts) and on_overflow(counts) run once per transition; with none
of them, each transition is one line on sys.stderr. A recovery first delivers a
WARN gap record naming the records dropped since the last delivery. The first
time the queue is empty after a recovery, another gap record names the records
dropped after the first was built.

A record logged on the delivery thread, or from a transition callback, goes to
the other handlers only.

resolved_handler(native=handler) adds the native handler an adopter installs
beside the facade [LOG-S15]. While this machine answers that it offers no
logging service, records go to that stdlib logging.Handler and are counted
native, after one line naming the reason. The machine is asked again every
NATIVE_RECHECK_INTERVAL seconds, and a runtime installed later takes over.
"""
import collections
import collections.abc
import datetime
import logging
import os
import random
import socket
import sys
import threading
import time
from collections import namedtuple

import {{package}} as rec

DEFAULT_MAX_MESSAGE_BYTES = {{c.max_message_bytes}}
DEFAULT_CAPACITY = {{c.default_async_capacity}}
DEFAULT_WRITE_TIMEOUT = {{c.default_write_timeout_ms}} / 1000
DEFAULT_INITIAL_BACKOFF = {{c.default_initial_backoff_ms}} / 1000
DEFAULT_MAX_BACKOFF = {{c.default_max_backoff_ms}} / 1000
# close() waits this long for the queue by default.
DEFAULT_CLOSE_TIMEOUT = {{c.default_close_timeout_ms}} / 1000
BACKOFF_JITTER = {{c.writer_backoff_jitter_percent}} / {{perHundred}}
GAP_MESSAGE = {{gap}}
UNKNOWN = -1
SELF = "self"
WARN = {{c.level_warn}}

NATIVE_RECHECK_INTERVAL = {{c.native_recheck_interval_ms}} / 1000
_NATIVE = object()  # a sink's write result: the native handler took the record
_NOT_INSTALLED = "install OpenAbstractions"  # abstraction.ipc.Library with no native client and no installation

# The attributes every LogRecord carries; any other key in a record's __dict__
# came from extra= (or a filter) and is carried as an attribute [LOG-R5].
_STANDARD = frozenset(logging.LogRecord("", logging.INFO, "", 0, "", None, None).__dict__) | {"message", "asctime"}

HandlerCounts = namedtuple("HandlerCounts", "accepted dropped written failed abandoned queued failing last_error native",
                           defaults=(0,))
HandlerCounts.__doc__ = """A snapshot of a ServiceHandler [LOG-S13].

Every handled record is exactly one of accepted or dropped. Every accepted record
ends as exactly one of written, native (taken by the native handler while the
machine offered no logging service [LOG-S15]), failed (a record that can never
be delivered, or the record being delivered when close reached its timeout) or
abandoned (behind it), or is still queued. failing: the latest delivery failed and the handler is retrying.
last_error: repr of the latest failure, or ""."""


class DeliveryTimeout(TimeoutError):
    """A delivery did not return within write_timeout."""


def service_level(levelno):
    """A Python level number on the service's scale: logging.DEBUG, INFO, WARNING
    and ERROR at the generated LEVEL_DEBUG, LEVEL_INFO, LEVEL_WARN and
    LEVEL_ERROR, and a level between two of them at its place between them."""
    if isinstance(levelno, bool) or not isinstance(levelno, int):
        raise TypeError("level must be an int")
    return {{c.level_info}} + (levelno - logging.INFO) * ({{c.level_warn}} - {{c.level_info}}) // (logging.WARNING - logging.INFO)


def _python_level(level):
    """service_level's inverse: a service level as a Python level number."""
    return logging.INFO + (level - {{c.level_info}}) * (logging.WARNING - logging.INFO) // ({{c.level_warn}} - {{c.level_info}})


def timestamp(created):
    moment = datetime.datetime.fromtimestamp(created, datetime.timezone.utc)
    return moment.strftime("%Y-%m-%dT%H:%M:%S.%fZ")


def claim(program=""):
    """The writer's own attestation: hop 0, mechanism self, unverified."""
    return rec.{{Attestation}}({{a.by}}=SELF, {{a.verified}}=False, {{a.hop}}=0, {{a.program}}=program, {{a.host}}=socket.gethostname(),
                           {{a.uid}}=UNKNOWN, {{a.gid}}=UNKNOWN, {{a.pid}}=os.getpid())


def _bounded(text, limit):
    data = text.encode("utf-8", "replace")
    if len(data) <= limit:
        return data.decode("utf-8"), False
    return data[:limit].decode("utf-8", "ignore"), True


def _text(value):
    """An attribute value as a string [LOG-R5]: a bool as true or false, None as
    the empty string, anything else as str() gives it."""
    if isinstance(value, bool):
        return "true" if value else "false"
    if value is None:
        return ""
    try:
        return str(value)
    except Exception:
        return "<%s>" % type(value).__name__


def _flatten(key, value, out, seen):
    """value under key, a nested mapping as dotted keys [LOG-R6]. A key already
    in out keeps its value."""
    if isinstance(value, collections.abc.Mapping):
        if id(value) in seen:
            return
        seen.add(id(value))
        for inner, item in value.items():
            _flatten(key + "." + _text(inner), item, out, seen)
        seen.discard(id(value))
        return
    out.setdefault(key, value)


def _extras(record, attrs, limit):
    """The record's extra= keys into attrs, each a bounded string; the
    handler's own attributes stay."""
    flat = {}
    for key, value in record.__dict__.items():
        if key not in _STANDARD:
            _flatten(key, value, flat, set())
    for key, value in flat.items():
        if key in attrs:
            continue
        text, cut = _bounded(_text(value), limit)
        attrs[key] = text
        if cut:
            attrs.setdefault(key + ".truncated", "true")
            attrs[{{truncated}}] = "true"


def to_record(record, *, program="", max_message_bytes=DEFAULT_MAX_MESSAGE_BYTES):
    """One logging.LogRecord as a generated {{Record}} carrying the writer's claim."""
    try:
        message = record.getMessage()
    except Exception:
        message = str(record.msg)
    attrs = {"logger": str(record.name), "source": "%s:%d" % (record.pathname, record.lineno)}
    if record.threadName:
        attrs["thread"] = str(record.threadName)
    if record.exc_info:
        text, cut = _bounded(logging.Formatter().formatException(record.exc_info), max_message_bytes)
        attrs["exception"] = text
        if cut:
            attrs["exception.truncated"] = "true"
            attrs[{{truncated}}] = "true"
    message, cut = _bounded(message, max_message_bytes)
    if cut:
        attrs[{{truncated}}] = "true"
    _extras(record, attrs, max_message_bytes)
    return rec.{{Record}}({{r.schema}}=1, {{r.time}}=timestamp(record.created), {{r.level}}=service_level(record.levelno),
                      {{r.msg}}=message, {{r.identity}}=[claim(program)], {{r.attrs}}=attrs)


def undeliverable(error):
    """Whether no retry can deliver the record: it does not encode (the
    generated Refusal), or the transport refused it before sending because it
    exceeds what the call can carry (abstraction.ipc's FrameError with the
    too_large or invalid_argument status and nothing transferred)."""
    if isinstance(error, rec.Refusal):
        return True
    if type(error).__name__ != "FrameError":
        return False
    try:
        from abstraction.ipc import FrameError, INVALID_ARGUMENT, TOO_LARGE
    except ImportError:
        return False
    return isinstance(error, FrameError) and error.status in (INVALID_ARGUMENT, TOO_LARGE) and not error.transferred


def failure_class(error):
    """The default reporter's name for a failure: the resolution status, timeout or write_failed."""
    status = getattr(error, "status", None)
    if type(error).__name__ == "ResolutionError" and isinstance(status, str):
        return status
    if isinstance(error, TimeoutError):
        return "timeout"
    return "write_failed"


def _report(line):
    stream = sys.stderr
    if stream is not None:
        stream.write(line + "\n")
        stream.flush()


def report_failure(error, counts):
    _report("abstraction.logging: service unreachable (%s); %d queued, %d dropped"
            % (failure_class(error), counts.queued, counts.dropped))


def report_overflow(counts):
    _report("abstraction.logging: queue full, dropping newest records; %d queued, %d dropped"
            % (counts.queued, counts.dropped))


def report_recovery(counts):
    _report("abstraction.logging: delivering again; %d dropped" % counts.dropped)


def _jittered(delay):
    return delay * (1 - BACKOFF_JITTER + 2 * BACKOFF_JITTER * random.random())


def _positive(name, value):
    if isinstance(value, bool) or not isinstance(value, (int, float)) or not value > 0:
        raise ValueError(name + " must be a positive number")


class _Attempt:
    __slots__ = ("sink", "record", "done", "error", "result", "event")

    def __init__(self, sink, record):
        self.sink, self.record, self.done, self.error, self.result = sink, record, False, None, None
        self.event = threading.Event()


class _BoundedWriter:
    """Calls sink.write on a thread of its own, one record at a time, so the
    delivery thread can stop waiting for a delivery that exceeds its timeout."""

    def __init__(self, owner):
        self._owner = owner
        self._requests = collections.deque()
        self._ready = threading.Condition()
        self._pending = None
        self._current = None
        self.thread = threading.Thread(target=self._loop, name="abstraction.logging writer", daemon=True)
        self.thread.start()

    def _loop(self):
        while True:
            with self._ready:
                while not self._requests:
                    self._ready.wait()
                attempt = self._requests.popleft()
            if attempt is None:
                return
            try:
                attempt.result = attempt.sink.write(attempt.record)
            except BaseException as error:
                # A delivery failure of any kind goes back to the delivery thread.
                attempt.error = error
            attempt.done = True
            attempt.event.set()

    def _wait(self, attempt, timeout):
        # close() sets the stop flag before it wakes the current wait, so a wait
        # that starts after the wake sees the flag.
        self._current = attempt
        try:
            if not self._owner._stop.is_set():
                attempt.event.wait(timeout)
        finally:
            self._current = None
        return attempt.done

    def deliver(self, sink, record, timeout):
        if self._pending is not None:
            if not self._wait(self._pending, timeout):
                raise DeliveryTimeout("abstraction.logging: delivery exceeded its write timeout: "
                                      "an earlier delivery has not returned")
            self._pending = None
        attempt = _Attempt(sink, record)
        with self._ready:
            self._requests.append(attempt)
            self._ready.notify()
        if not self._wait(attempt, timeout):
            self._pending = attempt
            raise DeliveryTimeout("abstraction.logging: delivery exceeded its write timeout (%gs)" % timeout)
        if attempt.error is not None:
            raise attempt.error
        return attempt.result

    def wake(self):
        current = self._current
        if current is not None:
            current.event.set()

    def stop(self):
        with self._ready:
            self._requests.append(None)
            self._ready.notify()


class ServiceHandler(logging.Handler):
    """Queues each handled LogRecord and delivers it to one {{package}} sink."""

    def __init__(self, sink, *, program="", level=logging.NOTSET, max_message_bytes=DEFAULT_MAX_MESSAGE_BYTES,
                 capacity=DEFAULT_CAPACITY, write_timeout=DEFAULT_WRITE_TIMEOUT,
                 initial_backoff=DEFAULT_INITIAL_BACKOFF, max_backoff=DEFAULT_MAX_BACKOFF, rebind=None,
                 on_failure=None, on_recovery=None, on_overflow=None):
        if not callable(getattr(sink, "write", None)):
            raise TypeError("sink must provide write({{Record}})")
        if not isinstance(program, str):
            raise TypeError("program must be a str")
        if isinstance(max_message_bytes, bool) or not isinstance(max_message_bytes, int) or max_message_bytes < 1:
            raise ValueError("max_message_bytes must be a positive int")
        if isinstance(capacity, bool) or not isinstance(capacity, int) or capacity < 1:
            raise ValueError("capacity must be a positive int")
        if write_timeout is not None:
            _positive("write_timeout", write_timeout)
        _positive("initial_backoff", initial_backoff)
        _positive("max_backoff", max_backoff)
        for name, callback in (("rebind", rebind), ("on_failure", on_failure), ("on_recovery", on_recovery),
                               ("on_overflow", on_overflow)):
            if callback is not None and not callable(callback):
                raise TypeError(name + " must be callable")
        super().__init__(level)
        if on_failure is None and on_recovery is None and on_overflow is None:
            on_failure, on_recovery, on_overflow = report_failure, report_recovery, report_overflow
        self._sink = sink
        self._program = program
        self._limit = max_message_bytes
        self._capacity = capacity
        self._write_timeout = write_timeout
        self._initial_backoff = initial_backoff
        self._max_backoff = max_backoff
        self._rebind = rebind
        self._on_failure = on_failure
        self._on_recovery = on_recovery
        self._on_overflow = on_overflow
        self._local = threading.local()
        self._cond = threading.Condition()
        self._queue = collections.deque()
        self._accepted = self._dropped = self._written = self._failed = self._abandoned = self._native = 0
        self._failing = False
        self._last_error = ""
        self._overflowing = False
        self._since = 0  # the current failure began, or the previous gap record's until while draining
        self._until = 0  # the until of the latest gap record built
        self._lost = 0  # dropped records no delivered gap record reported
        self._reported = 0  # the dropped count the latest gap record carries
        self._draining = False  # a recovery happened and the queue has not been empty since
        self._closed = False
        self._stop = threading.Event()
        self._writer = _BoundedWriter(self) if write_timeout is not None else None
        self._thread = threading.Thread(target=self._run, name="abstraction.logging delivery", daemon=True)
        self._own = {self._writer.thread.ident} if self._writer is not None else set()
        self._thread.start()
        self._own.add(self._thread.ident)

    def counts(self):
        with self._cond:
            return self._snapshot()

    def _snapshot(self):
        return HandlerCounts(self._accepted, self._dropped, self._written, self._failed, self._abandoned,
                             len(self._queue), self._failing, self._last_error, self._native)

    def handle(self, record):
        # The delivery threads never enter the handler lock: logging.shutdown
        # holds it while close() waits for them.
        if threading.get_ident() in self._own:
            return False
        return super().handle(record)

    def emit(self, record):
        if getattr(self._local, "active", False):
            return
        self._local.active = True
        try:
            try:
                converted = to_record(record, program=self._program, max_message_bytes=self._limit)
            except Exception:
                self.handleError(record)
                return
            with self._cond:
                if self._closed:
                    return
                if len(self._queue) < self._capacity:
                    self._queue.append(converted)
                    self._accepted += 1
                    self._cond.notify_all()
                    return
                self._dropped += 1
                self._lost += 1
                first = not self._overflowing
                self._overflowing = True
                snapshot = self._snapshot()
            if first and self._on_overflow is not None:
                self._on_overflow(snapshot)
        finally:
            self._local.active = False

    def flush(self, timeout=None):
        """Wait until the queue is empty, the handler is failing, or timeout (write_timeout) passes."""
        limit = time.monotonic() + (timeout if timeout is not None else (self._write_timeout or DEFAULT_WRITE_TIMEOUT))
        with self._cond:
            while self._queue and not self._failing and not self._stop.is_set():
                remaining = limit - time.monotonic()
                if remaining <= 0:
                    return
                self._cond.wait(remaining)

    def close(self, timeout=DEFAULT_CLOSE_TIMEOUT):
        """Stop accepting records and deliver the queue for up to timeout seconds.

        At the timeout the record being delivered is counted failed and the
        records behind it abandoned. Returns the counts."""
        with self._cond:
            self._closed = True
            self._cond.notify_all()
        if self._thread.ident != threading.get_ident():
            self._thread.join(timeout)
            if self._thread.is_alive():
                self._stop.set()
                with self._cond:
                    self._cond.notify_all()
                if self._writer is not None:
                    self._writer.wake()
                    self._thread.join()
        if self._writer is not None and not self._thread.is_alive():
            self._writer.stop()
        super().close()
        return self.counts()

    def _run(self):
        while True:
            try:
                self._report_drained()
            except Exception as error:
                if self._stop.is_set() or not self._retry(error):
                    self._give_up()
                    return
                continue
            record = self._next()
            if record is None:
                return
            try:
                result = self._deliver(record)
            except Exception as error:
                if undeliverable(error):
                    # No retry delivers this record: counted failed, it leaves
                    # the queue and the next record goes at once [LOG-S12].
                    with self._cond:
                        self._pop()
                        self._failed += 1
                        self._last_error = repr(error)
                        self._cond.notify_all()
                    continue
                if self._stop.is_set() or not self._retry(error):
                    self._give_up()
                    return
            else:
                with self._cond:
                    self._pop()
                    if result is _NATIVE:
                        self._native += 1
                    else:
                        self._written += 1
                    if not self._draining:
                        self._lost = 0
                    self._cond.notify_all()

    def _report_drained(self):
        """The first time the queue is empty after a recovery, deliver a gap record
        for the records dropped after the recovery's gap record was built [LOG-S13]."""
        with self._cond:
            if not self._draining or self._queue:
                return
            if self._lost == 0:
                self._draining = False
                return
        self._deliver(self._gap_record())
        with self._cond:
            self._lost -= self._reported
            self._since = self._until

    def _next(self):
        with self._cond:
            while True:
                if self._stop.is_set():
                    self._abandoned += len(self._queue)
                    self._queue.clear()
                    self._cond.notify_all()
                    return None
                if self._queue:
                    return self._queue[0]
                if self._closed:
                    return None
                self._cond.wait()

    def _deliver(self, record):
        if self._writer is None:
            return self._sink.write(record)
        return self._writer.deliver(self._sink, record, self._write_timeout)

    def _rebind_once(self):
        if self._rebind is None:
            return
        sink = self._rebind()
        if not callable(getattr(sink, "write", None)):
            raise TypeError("rebind must return a sink with write({{Record}})")
        self._sink = sink

    def _retry(self, cause):
        with self._cond:
            self._failing = True
            self._last_error = repr(cause)
            if not self._draining:
                self._since = time.time()
            self._cond.notify_all()
        try:
            self._rebind_once()
        except Exception as error:
            cause = error
        with self._cond:
            self._last_error = repr(cause)
            snapshot = self._snapshot()
        if self._on_failure is not None:
            self._on_failure(cause, snapshot)
        delay = self._initial_backoff
        while True:
            if self._stop.wait(_jittered(delay)):
                return False
            delay = min(2 * delay, self._max_backoff)
            try:
                self._rebind_once()
                self._deliver(self._gap_record())
            except Exception as error:
                if self._stop.is_set():
                    return False
                with self._cond:
                    self._last_error = repr(error)
                continue
            if self._stop.is_set():
                return False
            with self._cond:
                self._failing = False
                self._lost -= self._reported
                self._since = self._until
                self._draining = True
                snapshot = self._snapshot()
            if self._on_recovery is not None:
                self._on_recovery(snapshot)
            return True

    def _gap_record(self):
        with self._cond:
            since, lost = self._since, self._lost
            until = time.time()
            self._reported, self._until = lost, until
        return rec.{{Record}}({{r.schema}}=1, {{r.time}}=timestamp(until), {{r.level}}=WARN, {{r.msg}}=GAP_MESSAGE, {{r.identity}}=[claim(self._program)],
                          {{r.attrs}}={"dropped": str(lost), "since": timestamp(since), "until": timestamp(until)})

    def _give_up(self):
        with self._cond:
            if self._queue:
                self._pop()
                self._failed += 1
            self._abandoned += len(self._queue)
            self._queue.clear()
            self._cond.notify_all()

    def _pop(self):
        self._queue.popleft()
        if not self._queue:
            self._overflowing = False


def not_offered(error):
    """Whether a resolution failure is a definite answer that this machine
    offers no logging service [LOG-S15]: the resolver's unavailable, a
    platform no runtime supports, or no OA installation. No installation is
    abstraction.ipc finding no native client and no recorded installation, or,
    on Windows, default discovery's runtime_unavailable with no installation
    recorded in the registry."""
    if type(error).__name__ == "ResolutionError":
        status = getattr(error, "status", None)
        if status == "unavailable" or getattr(error, "platform", None) is not None:
            return True
        if (status == "runtime_unavailable" and sys.platform == "win32"
                and str(getattr(error, "looked_for", "")).startswith("the installed runtime")):
            from abstraction.ipc import _native
            return _native.installed_library_path() is None
        return False
    return isinstance(error, ValueError) and str(error).startswith(_NOT_INSTALLED)


def _reason(error):
    status = getattr(error, "status", None)
    return status if type(error).__name__ == "ResolutionError" and isinstance(status, str) else "runtime_unavailable"


def _parse_time(text):
    try:
        moment = datetime.datetime.strptime(text, "%Y-%m-%dT%H:%M:%S.%fZ")
    except (TypeError, ValueError):
        return time.time()
    return moment.replace(tzinfo=datetime.timezone.utc).timestamp()


class _NativeFallback:
    """The sink of a resolved_handler given a native handler [LOG-S15].

    It writes to the resolved service, and to the native handler while the
    machine answers that it offers no logging service."""

    def __init__(self, resolve, native, program):
        self._resolve, self._native, self._program = resolve, native, program
        self._sink = None
        self._active = False
        self._recheck = 0

    def bind(self):
        """Resolve now. A not-offered answer activates the fallback; any other
        failure raises. Returns this sink, as ServiceHandler's rebind expects."""
        try:
            sink = self._resolve()
        except Exception as error:
            # A failure after a successful binding is that binding's, and its
            # records wait for the service [LOG-S12].
            if self._sink is not None or not not_offered(error):
                raise
            self._recheck = time.monotonic() + NATIVE_RECHECK_INTERVAL
            if not self._active:
                self._active = True
                self._line(logging.WARNING, "{{contract}} not offered: " + _reason(error))
            return self
        self._sink = sink
        if self._active:
            self._active = False
            self._line(logging.INFO, "{{contract}} offered again; records go to the service")
        return self

    def write(self, record):
        if self._active and time.monotonic() >= self._recheck:
            self.bind()
        if self._active:
            return self._to_native(record)
        return self._sink.write(record)

    def _emit(self, log):
        if log.levelno >= self._native.level:
            try:
                self._native.handle(log)
            except Exception:
                # The native handler is the adopter's; a failure there has nowhere else to go.
                pass

    def _line(self, levelno, message):
        self._emit(logging.LogRecord("abstraction.logging", levelno, "", 0, message, None, None))

    def _to_native(self, record):
        """The record with its time, level, message and attributes; the identity
        chain stays behind, because no receiving service stamps it."""
        attrs = dict(record.{{r.attrs}} or {})
        source = attrs.pop("source", "")
        pathname, _, line = source.rpartition(":")
        log = logging.LogRecord(attrs.pop("logger", self._program or "root"), _python_level(record.{{r.level}}),
                                pathname, int(line) if line.isdigit() else 0, record.{{r.msg}}, None, None)
        log.created = _parse_time(record.{{r.time}})
        log.msecs = (log.created - int(log.created)) * 1000
        thread = attrs.pop("thread", None)
        if thread is not None:
            log.threadName = thread
        exception = attrs.pop("exception", None)
        if exception is not None:
            log.exc_text = exception
        for key, value in attrs.items():
            log.__dict__.setdefault(key, value)
        self._emit(log)
        return _NATIVE


def resolved_handler(machine_factory=None, *, program="", scope=None, native=None, **options):
    """Resolve {{contract}} now and return a ServiceHandler that
    rebinds through the same resolution [LOG-S11, LOG-S12].

    machine_factory returns an object with resolve_logging_sink(); the default is
    abstraction.facade.client.Machine, whose default discovery selects the
    installed runtime again at each rebind. scope is an
    abstraction.facade.Scope and defaults to Scope.LOCAL. The resolution error
    of an absent service is raised here, and no handler is made.

    native is a stdlib logging.Handler the adopter installs beside the facade,
    for example logging.StreamHandler() [LOG-S15]. When the machine answers
    that it offers no logging service (see not_offered), the handler is made,
    and records go to native until a recheck finds the service. Every other
    resolution error is still raised here."""
    if machine_factory is None:
        from abstraction.facade.client import Machine as machine_factory
    if scope is None:
        from abstraction.facade import Scope
        scope = Scope.LOCAL

    def resolve():
        return machine_factory().resolve_logging_sink(scope=scope)

    if native is None:
        return ServiceHandler(resolve(), program=program, rebind=resolve, **options)
    if not callable(getattr(native, "handle", None)) or not isinstance(getattr(native, "level", None), int):
        raise TypeError("native must be a logging.Handler")
    fallback = _NativeFallback(resolve, native, program).bind()
    return ServiceHandler(fallback, program=program, rebind=fallback.bind, **options)
`

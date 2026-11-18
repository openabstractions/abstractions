package main

// The Python App Model binding's template text (abi_python.go). Tokens:
// {{constants}}, {{structures}} and {{signatures}} are written from the abi
// block, and {{Enum.member}} names each enum constant.

const pyAbiInitTemplate = `"""Python callbacks and transport on the shared native application-model core
(CONTRACT.md "Application model"; ui-r2 section 7.1)."""

from .core import Refuse, Call, Context, Job, Registry
from .mcp import Server, hints, serve, serve_owned

__all__ = ["Refuse", "Call", "Context", "Job", "Registry", "Server", "hints", "serve", "serve_owned"]
`

const pyAbiCoreTemplate = `"""Application-owned callbacks on the facade's shared native AppModel core.

Revision, proposal, replay, undo, schema and job behavior lives in cpp/src.
The Python binding owns callable references, buffers and callback scheduling.
"""
from ._native_core import Refuse, Call, Context, Job, Registry

__all__ = ["Refuse", "Call", "Context", "Job", "Registry"]
`

const pyAbiMcpTemplate = `"""Transport scheduling for the facade's shared native MCP session."""
from ._native_mcp import Server, hints, serve, serve_owned, serve_owned_frames, _wire, protocol_versions

__all__ = ["Server", "hints", "serve", "serve_owned", "serve_owned_frames"]


def __getattr__(name):
    if name == "PROTOCOL_VERSIONS":
        return protocol_versions()
    raise AttributeError(name)
`

const pyAbiNativeCoreTemplate = `"""Scheduling and ownership glue for the facade's application-local core.

The packaged native component owns records, revisions, admission, proposals,
replay and undo. This module retains Python callables and copies ABI buffers.
Application callbacks run on their requesting thread, outside native calls.
"""
import ctypes as C
import json
import os
import queue
import select
import sys
import threading
import time
import weakref
from pathlib import Path

from abstraction.facade import appmodel as rec
from abstraction.facade import applications as native
from abstraction.facade import registration


class Bytes(C.Structure):
    _fields_ = [("data", C.c_char_p), ("size", C.c_size_t)]

    @classmethod
    def of(cls, value):
        raw = value if isinstance(value, bytes) else value.encode("utf-8")
        return cls(raw, len(raw))


class Buffer(C.Structure):
    _fields_ = [("data", C.c_void_p), ("capacity", C.c_size_t), ("size", C.c_size_t)]


class Error(C.Structure):
    _fields_ = [("word", C.c_char_p), ("offset", C.c_size_t)]

class NativeRefusal(ValueError):
    def __init__(self, word, offset):
        self.word, self.offset = word, offset
        super().__init__("%s at byte %d" % (word, offset))


{{constants}}
{{structures}}
if sys.platform == "win32":
    _kernel32 = C.WinDLL("kernel32", use_last_error=True)
    _kernel32.CreateEventW.argtypes, _kernel32.CreateEventW.restype = [C.c_void_p, C.c_int, C.c_int, C.c_wchar_p], C.c_void_p
    _kernel32.SetEvent.argtypes, _kernel32.SetEvent.restype = [C.c_void_p], C.c_int
    _kernel32.CloseHandle.argtypes, _kernel32.CloseHandle.restype = [C.c_void_p], C.c_int
    _kernel32.WaitForMultipleObjects.argtypes = [C.c_uint32, C.POINTER(C.c_void_p), C.c_int, C.c_uint32]
    _kernel32.WaitForMultipleObjects.restype = C.c_uint32
    _INFINITE, _WAIT_FAILED = 0xFFFFFFFF, 0xFFFFFFFF


class _Target(queue.Queue):
    """One waiter's queue. put() wakes wait(), which also returns when the
    native core's wait handle (ABI3) reports that next() has work."""

    def __init__(self):
        super().__init__()
        if sys.platform == "win32":
            self._event = _kernel32.CreateEventW(None, 0, 0, None)
            if not self._event:
                raise C.WinError(C.get_last_error())
        else:
            self._read, self._write = os.pipe()
            os.set_blocking(self._read, False)
            os.set_blocking(self._write, False)

    def put(self, item, block=True, timeout=None):
        super().put(item, block, timeout)
        if sys.platform == "win32":
            if not _kernel32.SetEvent(self._event):
                raise C.WinError(C.get_last_error())
        else:
            try:
                os.write(self._write, b"\0")
            except BlockingIOError:
                pass  # the pipe already holds a wake

    def wait(self, ready):
        if sys.platform == "win32":
            handles = (C.c_void_p * 2)(ready, self._event)
            if _kernel32.WaitForMultipleObjects(2, handles, 0, _INFINITE) == _WAIT_FAILED:
                raise C.WinError(C.get_last_error())
            return
        poller = select.poll()
        poller.register(ready, select.POLLIN)
        poller.register(self._read, select.POLLIN)
        poller.poll()
        try:
            while os.read(self._read, 64):
                pass
        except BlockingIOError:
            pass

    def __del__(self):
        if sys.platform == "win32":
            if getattr(self, "_event", None):
                _kernel32.CloseHandle(self._event)
        elif hasattr(self, "_write"):
            os.close(self._read)
            os.close(self._write)


def _json(value):
    return json.dumps(value, ensure_ascii=False, separators=(",", ":")).encode("utf-8")


def packaged_library():
    """Only the component packaged with this client; no runtime discovery."""
    try:
        from abstraction_facade_native import library_path
        return library_path()
    except (ImportError, OSError) as error:
        raise RuntimeError("AppModel native component unavailable; install abstraction-facade-client[appmodel]") from error


class Library:
    def __init__(self, path):
        try:
            self.dll = C.CDLL(str(path))
        except OSError as error:
            raise RuntimeError("AppModel native component unavailable") from error
        self.gate = threading.RLock()
        p, u, b, err = C.c_void_p, C.c_uint64, Bytes, C.POINTER(Error)
        signatures = {
{{signatures}}        }
        try:
            for name, (args, result) in signatures.items():
                function = getattr(self.dll, "oa_appmodel_" + name)
                function.argtypes, function.restype = args, result
                setattr(self, name, function)
        except AttributeError as error:
            raise RuntimeError("AppModel native component unavailable: required export") from error
        if self.abi_version() != _ABI_VERSION:
            raise RuntimeError("unsupported packaged AppModel ABI")

    def checked(self, name, *args):
        error = Error()
        with self.gate:
            status = getattr(self, name)(*args, C.byref(error))
        if status != {{Status.ok}}:
            if status == {{Status.invalid}}:
                raise NativeRefusal((error.word or b"invalid").decode(), error.offset)
            raise RuntimeError("AppModel native status %d" % status)

    def simple(self, name, *args):
        with self.gate:
            status = getattr(self, name)(*args)
        if status:
            raise RuntimeError("AppModel native status %d" % status)

    def buffer(self, name, *args, errors=False, empty=False):
        out, error, storage = Buffer(), Error(), None
        while True:
            tail = (C.byref(out), C.byref(error)) if errors else (C.byref(out),)
            with self.gate:
                status = getattr(self, name)(*args, *tail)
            if status == {{Status.empty}} and empty:
                return None
            if status == {{Status.buffer}}:
                storage = C.create_string_buffer(max(1, out.size))
                out.data, out.capacity = C.cast(storage, C.c_void_p), len(storage)
                continue
            if status == {{Status.invalid}} and errors:
                raise NativeRefusal((error.word or b"invalid").decode(), error.offset)
            if status:
                raise RuntimeError("AppModel native status %d" % status)
            return b"" if storage is None else storage.raw[:out.size]


class Refuse(Exception):
    """A handler's refusal: an outcome, a reason and, with an app: reason,
    one sentence of the application's own fixed wording (FAC-M11)."""
    def __init__(self, outcome, reason="", detail=""):
        self.outcome, self.reason, self.detail = str(outcome), reason, detail
        super().__init__(self.outcome + ": " + reason)


class Call:
    """One command call. by_person is True when the gateway marked it as the
    person's, made through OA's Panel; only an instance whose description lists
    the extension by_person receives the mark (FAC-M9, FAC-M14)."""
    def __init__(self, context, handle, invocation, command, by_person=False):
        self.context, self._handle, self.by_person = context, handle, by_person
        self.command, self.mode = command, str(invocation.mode)
        self.invocation = invocation
        self.arguments = json.loads(invocation.arguments)
        self.arguments_raw = invocation.arguments
        self.undo = None

    def commit(self):
        return self.context.commit(call=self)


class Job:
    def __init__(self, context):
        self.context, self._registry = context, context.registry
        handle = C.c_uint64()
        storage = C.create_string_buffer(128)
        out = Buffer(C.cast(storage, C.c_void_p), len(storage), 0)
        self._registry._lib.checked("job_start", self._registry._handle, context._handle, C.byref(handle), C.byref(out))
        self._handle, self.id = handle.value, storage.raw[:out.size].decode()

    def finish(self, effects=None):
        self._registry._lib.checked("job_finish", self._registry._handle, self._handle, Bytes.of(_json(effects or {})), Bytes.of(""))

    def fail(self, reason):
        self._registry._lib.checked("job_finish", self._registry._handle, self._handle, Bytes.of("{}"), Bytes.of(reason))

    def __del__(self):
        registry = getattr(self, "_registry", None)
        if registry is not None and registry._handle.value and hasattr(self, "_handle"):
            try:
                registry._lib.checked("job_release", registry._handle, self._handle)
            except Exception:
                pass


class Context:
    def __init__(self, registry, name, read, title):
        self.registry, self.name, self.title = registry, name, title
        self._read_state, self.closed = read, False
        handle = C.c_uint64()
        try:
            registry._lib.checked("context_open", registry._handle, Bytes.of(name), Bytes.of(title), self._projection(), C.byref(handle))
        except NativeRefusal as error:
            raise ValueError("%s:%s" % (error.word, name)) from error
        self._handle = handle.value

    def _projection(self):
        entities, collections = self._read_state()
        rows = [rec.Entity(id=e["id"], kind=e["kind"], label=e.get("label", ""),
                           parent=e.get("parent", ""), properties=_json(e.get("properties", {}))) for e in entities]
        cols = [rec.Collection(parent=parent, kind=kind, ids=list(ids))
                for parent, kinds in (collections or {}).items() for kind, ids in kinds.items()]
        return Projection(Bytes.of(b"[" + b",".join(rec.to_json(e) for e in rows) + b"]"),
                          Bytes.of(b"[" + b",".join(rec.to_json(c) for c in cols) + b"]"))

    def ref(self):
        return rec.from_json(rec.ContextRef, self.registry._buffer("context_ref", self._handle))

    @property
    def epoch(self):
        return self.ref().epoch

    @property
    def revision(self):
        return rec.from_json(rec.ContextEntry, self.registry._buffer("context_entry", self._handle)).revision

    def commit(self, call=None):
        if call is None:
            call = getattr(self.registry._thread, "call", None)
            if call is not None and call.context is not self:
                call = None
        raw = self.registry._buffer("commit_patch", self._handle, call._handle if call else 0, self._projection())
        self.registry._pump()
        return json.loads(raw) if raw else None

    def replace(self):
        self.registry._lib.checked("replace", self.registry._handle, self._handle, self._projection())
        self.registry._pump()

    def select(self, view, entities, focus=""):
        raw = rec.to_json(rec.Selection(view=view, entities=list(entities), focus=focus))
        self.registry._lib.checked("select", self.registry._handle, self._handle, Bytes.of(raw))

    def end_proposal(self, proposal):
        self.registry._lib.checked("end_proposal", self.registry._handle, self._handle, Bytes.of(proposal))

    def end_undo_group(self, group):
        self.registry._lib.checked("end_undo_group", self.registry._handle, self._handle, Bytes.of(group))
        self.registry._pump()

    def start_job(self):
        return Job(self)

    def close(self):
        self.registry._lib.checked("context_close", self.registry._handle, self._handle)
        self.closed = True
        self.registry._pump()

    def close_cause(self, reason, detail=""):
        """Close the context with the application's cause: calls naming it read
        unavailable with reason (app:<word>) and detail (FAC-M11)."""
        raw = rec.to_json(rec.ApplicationCause(reason=reason, detail=detail))
        self.registry._lib.checked("context_close_cause", self.registry._handle, self._handle, Bytes.of(raw))
        self.closed = True
        self.registry._pump()

    def __del__(self):
        registry = getattr(self, "registry", None)
        if registry is not None and registry._handle.value and getattr(self, "closed", False) and hasattr(self, "_handle"):
            try:
                registry._lib.checked("context_release", registry._handle, self._handle)
            except Exception:
                pass


class Registry:
    _command_event = {{EventKind.command}}
    def __init__(self, instance, extensions=(), bounds=None, *, library=None):
        self._lib = Library(packaged_library() if library is None else library)
        self._handle = C.c_void_p()
        defaults = rec.from_json(rec.ContextBounds, self._lib.buffer("default_bounds"))
        merged = dict(vars(defaults), **(bounds or {}))
        self.bounds = rec.ContextBounds(**merged)
        self._lib.checked("create", Bytes.of(instance), Bytes.of(rec.to_json(self.bounds)),
                          Bytes.of(_json(list(extensions))), C.byref(self._handle))
        ready = C.c_uint64()
        self._lib.simple("wait_handle", self._handle, C.byref(ready))
        self._ready = ready.value
        self.instance, self.extensions, self.closed = instance, list(extensions), False
        self.kinds, self.commands, self.contexts, self.jobs = {}, {}, {}, {}
        self.listeners, self.on_proposal, self.on_reveal = [], None, None
        self._callbacks, self._callback_names, self._undo_owners = {}, {}, {}
        self._requests, self._context_handles = {}, weakref.WeakValueDictionary()
        self._native_contexts = {}
        self._sessions = []
        self._next_callback = 1
        self._pump_lock, self._lock = threading.Lock(), threading.RLock()
        self._thread = threading.local()

    def _callback(self, fn):
        with self._lock:
            value = self._next_callback
            self._next_callback += 1
            self._callbacks[value] = fn
            return value

    def _buffer(self, method, *args):
        return self._lib.buffer(method, self._handle, *args, errors=True)

    def kind(self, name, schema=None, title="", secret=(), derived=(), ephemeral=()):
        fields = [rec.KindField(name=f, role=rec.FieldRole(role))
                  for role, names in (("secret", secret), ("derived", derived), ("ephemeral", ephemeral)) for f in names]
        value = rec.Kind(name=name, title=title or name, schema=_json({"type":"object"} if schema is None else schema), fields=fields)
        try:
            self._lib.checked("kind", self._handle, Bytes.of(rec.to_json(value)))
        except NativeRefusal as error:
            raise ValueError("%s:%s" % (error.word, name)) from error
        self.kinds[name] = value
        self._pump()

    def command(self, name, handler, cls, input_schema=None, output_schema=None, title="", description="",
                targets=(), proposable=False, undoable=False, idempotent=False, long_running=False):
        try:
            self._lib.checked("declaration_prefix", self._handle, Bytes.of(name), Bytes.of(str(cls)))
        except NativeRefusal as error:
            raise ValueError("%s:%s" % (error.word, name)) from error
        schema = {"type":"object"} if input_schema is None else input_schema
        spec = rec.CommandSpec(name=name, title=title or name, description=description, class_=rec.CommandClass(str(cls)),
                               input_schema=_json(schema), output_schema=_json({"type":"object"} if output_schema is None else output_schema),
                               targets=list(targets), proposable=proposable, undoable=undoable,
                               idempotent=idempotent, long_running=long_running)
        token = self._callback(handler)
        try:
            self._lib.checked("command", self._handle, Bytes.of(rec.to_json(spec)), token)
        except Exception as error:
            self._callbacks.pop(token, None)
            if isinstance(error, NativeRefusal):
                raise ValueError("%s:%s" % (error.word, name)) from error
            raise
        self.commands[name] = (spec, handler, schema)
        self._callback_names[token] = name
        self._pump()

    def context(self, name, read, title=""):
        context = Context(self, name, read, title)
        self.contexts[name] = context
        self._context_handles[context._handle] = context
        self._native_contexts[context._handle] = context
        self._pump()
        return context

    def _pump(self):
        notifications = []
        with self._pump_lock:
            while True:
                event = Event()
                body = self._lib.buffer("next", self._handle, C.byref(event), errors=True, empty=True)
                if body is None:
                    break
                consumed, callback_target = False, None
                with self._lock:
                    sessions = list(self._sessions)
                for session in sessions:
                    used, ticket = session._accept(event, body)
                    if used:
                        consumed = True
                        break
                    if ticket:
                        callback_target = session._target(ticket)
                if consumed:
                    continue
                if event.kind in ({{EventKind.reply}}, {{EventKind.command}}, {{EventKind.reveal}}, {{EventKind.undo}}, {{EventKind.activate}}, {{EventKind.read}}, {{EventKind.fault}}):
                    with self._lock:
                        target = callback_target or self._requests.get(event.request)
                    if target is None:
                        raise RuntimeError("unowned AppModel event")
                    target.put((event, body))
                elif event.kind == {{EventKind.release}}:
                    self._callbacks.pop(event.callback, None)
                    self._callback_names.pop(event.callback, None)
                    self._undo_owners.pop(event.callback, None)
                elif event.kind == {{EventKind.context_retired}}:
                    self._native_contexts.pop(event.context, None)
                else:
                    notifications.append((event, body))
        for event, _ in notifications:
            what = {{{EventKind.updated}}: "updated", {{EventKind.contexts}}: "contexts", {{EventKind.tools}}: "tools"}.get(event.kind)
            if what:
                for listener in list(self.listeners):
                    listener(what, self._context_handles.get(event.context))
        if self.on_proposal:
            for event, raw in notifications:
                if event.kind == {{EventKind.proposals}} and raw:
                    answer = rec.from_json(rec.CommandResult, raw)
                    context = self._context_handles.get(event.context)
                    if context is not None:
                        for index in range(self.bounds.pending_proposals):
                            stores = [C.create_string_buffer(n) for n in (256, 1048576, 4096)]
                            outputs = [Buffer(C.cast(store, C.c_void_p), len(store), 0) for store in stores]
                            with self._lib.gate:
                                status = self._lib.proposal_at(self._handle, event.context, index, *(C.byref(out) for out in outputs), None)
                            if status == {{Status.empty}}:
                                break
                            if status:
                                raise RuntimeError("native proposal projection status %d" % status)
                            retained = rec.from_json(rec.CommandResult, stores[2].raw[:outputs[2].size])
                            if retained.proposal == answer.proposal:
                                invocation = rec.from_json(rec.Invocation, stores[1].raw[:outputs[1].size])
                                self.on_proposal(context, answer.proposal, stores[0].raw[:outputs[0].size].decode(),
                                                 json.loads(invocation.arguments), answer.summary)
                                break
        with self._lock:
            sessions = list(self._sessions)
        for session in sessions:
            session._flush()

    def _dispatch_callback(self, event, raw):
        owned = []
        try:
            self._complete_callback(event, raw, owned)
        except Exception:
            for token in owned:
                self._callbacks.pop(token, None)
                self._undo_owners.pop(token, None)
            self._lib.checked("callback_fault", self._handle, event.call)

    def _complete_callback(self, event, raw, owned):
        if event.kind == {{EventKind.activate}}:
            answer = self._callbacks[event.callback](raw)
            self._lib.checked("complete_activation", self._handle, event.call, Bytes.of(native.to_json(answer)))
            return
        context = self._context_handles[event.context]
        if event.kind == {{EventKind.read}}:
            projection = self._read_callback(context)
            if isinstance(projection, rec.ContextSnapshot):
                self._lib.checked("refuse_read", self._handle, event.call, Bytes.of(rec.to_json(projection)))
                return
            self._lib.checked("complete_read", self._handle, event.call, projection)
            return
        completion, previous = Completion(), getattr(self._thread, "call", None)
        call, undo_owner, undo_handle = None, None, None
        try:
            if event.kind == {{EventKind.command}}:
                invocation = rec.from_json(rec.Invocation, raw)
                command = self._callback_names[event.callback]
                marked = C.c_int(0)
                self._lib.checked("call_by_person", self._handle, event.call, C.byref(marked))
                call = Call(context, event.call, invocation, command, marked.value == 1)
                self._thread.call = call
                answer = self._callbacks[event.callback](call)
            elif event.kind == {{EventKind.undo}}:
                undo_owner = self._undo_owners[event.callback]
                undo_handle, undo_owner._handle = undo_owner._handle, event.call
                self._thread.call = undo_owner
                self._callbacks[event.callback]()
                answer = None
            else:
                reveal = rec.from_json(rec.Reveal, raw)
                answer = self._reveal_callback(context, reveal)
                if isinstance(answer, rec.CommandResult):
                    completion.outcome, completion.reason = Bytes.of(str(answer.outcome)), Bytes.of(answer.reason)
            if call and call.mode == "propose":
                completion.summary = Bytes.of("" if answer is None else str(answer))
            elif isinstance(answer, Job):
                completion.job = answer._handle
            else:
                completion.effects = Bytes.of(_json(answer if isinstance(answer, dict) else {}))
            if call and callable(call.undo):
                completion.undo = self._callback(call.undo)
                self._undo_owners[completion.undo] = call
                owned.append(completion.undo)
        except Refuse as refused:
            completion.outcome, completion.reason = Bytes.of(refused.outcome), Bytes.of(refused.reason)
            completion.detail = Bytes.of(refused.detail)
        finally:
            self._thread.call = previous
            if undo_owner is not None:
                undo_owner._handle = undo_handle
        completion.projection = context._projection()
        self._lib.checked("complete", self._handle, event.call, C.byref(completion))
        owned.clear()

    def _read_callback(self, context):
        return context._projection()

    def _reveal_callback(self, context, request):
        if self.on_reveal:
            self.on_reveal(context, list(request.entities), str(request.style))

    def _request(self, method, raw, kind):
        target = _Target()
        with self._lock:
            with self._lib.gate:
                request = self._lib.request_id(self._handle)
            if not request:
                raise RuntimeError("AppModel instance disposed")
            self._requests[request] = target
        try:
            parent = getattr(self._thread, "call", None)
            if parent is not None and method in self.commands:
                self._lib.checked("submit_from_call", self._handle, parent._handle, request, Bytes.of(method), Bytes.of(raw))
            else:
                self._lib.checked("submit", self._handle, request, Bytes.of(method), Bytes.of(raw))
            while True:
                self._pump()
                try:
                    event, body = target.get_nowait()
                except queue.Empty:
                    target.wait(self._ready)
                    continue
                if event.kind == {{EventKind.reply}}:
                    return rec.from_json(kind, body)
                if event.kind == {{EventKind.fault}}:
                    raise RuntimeError("native AppModel callback failed")
                self._dispatch_callback(event, body)
        finally:
            with self._lock:
                self._requests.pop(request, None)

    def describe(self):
        return self._request("app_describe", b"{}", rec.DescriptionResult)

    def list_contexts(self):
        return self._request("app_contexts", b"{}", rec.ContextPage)

    def read(self, request):
        return self._request("app_read", rec.to_json(request), rec.ContextSnapshot)

    def changes(self, request):
        return self._request("app_changes", rec.to_json(request), rec.ChangeBatch)

    def call(self, command, invocation):
        return self._request(command, rec.to_json(invocation), rec.CommandResult)

    def reveal(self, request):
        return self._request("app_reveal", rec.to_json(request), rec.CommandResult)

    def undo(self, request):
        return self._request("app_undo", rec.to_json(request), rec.CommandResult)

    def job(self, request):
        return self._request("app_job", rec.to_json(request), rec.CommandResult)

    def close(self):
        self._lib.checked("close", self._handle)
        self.closed = True
        self._pump()

    def _activation(self, session, application, verbs, handlers):
        if set(handlers) != {v.name for v in verbs} or any(not callable(fn) for fn in handlers.values()):
            raise ValueError("native activation handlers differ from declarations")
        for verb in verbs:
            token = self._callback(handlers[verb.name])
            try:
                self._lib.checked("session_activation", session, Bytes.of(application), Bytes.of(registration.to_json(verb)), token)
            except Exception:
                self._callbacks.pop(token, None)
                raise
        self._pump()

    def dispose(self):
        """Release native storage after binding-owned calls have retired.

        App-owned work keeps its Job/Registry reference. Unfinished reporting
        handles refuse disposal; closing mediation never
        stops that work or invokes an undo. Settled bounded history does not
        prevent disposal.
        """
        with self._lock:
            if self._requests or any(session._has_waiters() for session in self._sessions):
                raise RuntimeError("AppModel callbacks or waits still owned")
            with self._lib.gate:
                if self._lib.pending(self._handle):
                    raise RuntimeError("AppModel native requests still owned")
                for session in self._sessions:
                    session._dispose()
                self._sessions.clear()
                status = self._lib.destroy(self._handle)
                if status:
                    raise RuntimeError("AppModel native storage still owned")
                self._handle.value = None
            self._callbacks.clear()
            self._undo_owners.clear()

    def __del__(self):
        library, handle = getattr(self, "_lib", None), getattr(self, "_handle", None)
        if library is not None and handle is not None and handle.value:
            # A request/callback stack retains Registry. At ordinary collection
            # no foreign execution remains. BUSY preserves native storage if a
            # malformed caller abandoned an operation; it is never force-freed.
            with library.gate:
                if library.pending(handle) == 0:
                    for session in getattr(self, "_sessions", ()):
                        session._dispose()
                if library.destroy(handle) == 0:
                    handle.value = None
`

const pyAbiNativeMcpTemplate = `"""MCP buffer, callback-thread and transport glue for the common native core.

All envelope parsing, revisions, schemas, tools/resources, subscriptions and
cancellation decisions execute in the facade native component. Host tickets
route replies without inspecting JSON-RPC IDs in this binding.
"""
import copy
import ctypes as C
import json
import queue
import sys
import threading
import time

from ._native_core import Buffer, Bytes, Library, Registry, _Target
from . import _native_core
from abstraction.facade import appmodel as rec
from abstraction.facade import applications as native


class _Frame(dict):
    pass


def _view(raw):
    value = _Frame(json.loads(raw))
    value._native_bytes, value._native_value = raw, copy.deepcopy(dict(value))
    return value


def _wire(message):
    if type(message) is _Frame:
        if message != message._native_value:
            raise ValueError("native MCP output changed before serialization")
        return message._native_bytes
    return json.dumps(message, ensure_ascii=False, separators=(",", ":"), allow_nan=False).encode("utf-8")


def hints(spec):
    library = Library(_native_core.packaged_library())
    cls = spec if isinstance(spec, str) else str(spec.class_)
    idempotent = False if isinstance(spec, str) else bool(spec.idempotent)
    return json.loads(library.buffer("annotations", Bytes.of(cls), int(idempotent)))


def protocol_versions():
    library = Library(_native_core.packaged_library())
    return tuple(json.loads(library.buffer("protocol_versions")))


class Server:
    def __init__(self, registry, name="appmodel", version="0", send=None, activation=None):
        self.registry, self.send = registry, send or (lambda message: None)
        self._lib, self._handle = registry._lib, C.c_void_p()
        self._lock, self._output_lock = threading.RLock(), threading.Lock()
        self._requests, self._retired = {}, False
        self._lib.simple("session_create", registry._handle, Bytes.of(name), Bytes.of(version), C.byref(self._handle))
        try:
            if activation is not None:
                registry._activation(self._handle, activation["application"], activation["verbs"], activation["handlers"])
        except Exception:
            self._lib.simple("session_destroy", self._handle)
            self._handle.value = None
            registry._pump()
            raise
        with registry._lock:
            registry._sessions.append(self)

    def _target(self, ticket):
        with self._lock:
            return self._requests.get(ticket)

    def _has_waiters(self):
        with self._lock:
            return bool(self._requests)

    def _accept(self, event, body):
        if not self._handle.value:
            return False, 0
        consumed, ticket = C.c_int(), C.c_uint64()
        self._lib.simple("session_accept", self._handle, C.byref(event), Bytes.of(body), C.byref(consumed), C.byref(ticket))
        return bool(consumed.value), ticket.value

    def _flush(self):
        notifications = []
        with self._output_lock:
            if not self._handle.value:
                return
            while True:
                ticket = C.c_uint64()
                raw = self._lib.buffer("session_next", self._handle, C.byref(ticket), empty=True)
                if raw is None:
                    break
                if ticket.value:
                    target = self._target(ticket.value)
                    if target is None:
                        raise RuntimeError("unowned native MCP completion")
                    target.put(raw if raw else None)
                elif raw:
                    notifications.append(_view(raw))
        for message in notifications:
            self.send(message)

    def _begin(self, frame):
        if isinstance(frame, str):
            frame = frame.encode("utf-8")
        if not isinstance(frame, bytes):
            raise TypeError("MCP input is UTF-8 bytes")
        with self._lock:
            if self._retired:
                return None
            with self._lib.gate:
                ticket = self._lib.request_id(self.registry._handle)
            target = self._requests[ticket] = _Target()
            responding = C.c_int()
            try:
                self._lib.simple("session_receive", self._handle, ticket, Bytes.of(frame), C.byref(responding))
            except Exception:
                self._requests.pop(ticket, None)
                raise
            if not responding.value:
                self._requests.pop(ticket, None)
                ticket = None
        self.registry._pump()
        return (ticket, target) if ticket is not None else None

    def _wait(self, owned):
        if owned is None:
            return None
        ticket, target = owned
        try:
            while True:
                self.registry._pump()
                try:
                    item = target.get_nowait()
                except queue.Empty:
                    target.wait(self.registry._ready)
                    continue
                if isinstance(item, tuple):
                    self.registry._dispatch_callback(*item)
                else:
                    return None if item is None else _view(item)
        finally:
            with self._lock:
                self._requests.pop(ticket, None)

    def handle(self, frame):
        return self._wait(self._begin(frame))

    def call_tool(self, name, arguments):
        kind = self._lib.buffer("session_tool_kind", self._handle, Bytes.of(name)).decode()
        frame = b'{"jsonrpc":"2.0","id":0,"method":"tools/call","params":{"name":' + json.dumps(name).encode() + b',"arguments":' + (arguments.encode() if isinstance(arguments, str) else arguments) + b'}}'
        answer = self.handle(frame)
        if "error" in answer:
            raise RuntimeError("native AppModel callback failed")
        codec = native if kind == "HostActivationResult" else rec
        return codec.from_json(getattr(codec, kind), answer["result"]["content"][0]["text"].encode("utf-8"))

    def tools(self):
        return self.handle(b'{"jsonrpc":"2.0","id":0,"method":"tools/list"}')["result"]["tools"]

    def retire(self):
        with self._lock:
            if not self._retired:
                self._lib.simple("session_retire", self._handle)
                self._retired = True
        self._flush()

    def _dispose(self):
        with self._lock:
            if self._handle.value:
                self._lib.simple("session_destroy", self._handle)
                self._handle.value = None

    def serve(self, stdin=None, stdout=None):
        stdin, stdout = stdin or sys.stdin.buffer, stdout or sys.stdout.buffer
        def write(raw):
            stdout.write(raw + b"\n")
            stdout.flush()
        self._serve((line for line in stdin if line.strip()), write)

    def serve_owned_frames(self, read_frame, write_frame, retire):
        if not all(callable(fn) for fn in (read_frame, write_frame, retire)):
            raise TypeError("native MCP requires frame I/O and retirement callbacks")
        self._serve(iter(read_frame, None), write_frame, retire)

    def _serve(self, messages, write, retire=None, drain=False):
        writer_lock, workers, failures = threading.Lock(), [], []
        ended = threading.Event()
        def finish():
            if not ended.is_set():
                ended.set()
                self.retire()
                if retire is not None:
                    retire()
        def send(message):
            if message is None:
                return
            with writer_lock:
                if ended.is_set():
                    return
                try:
                    raw = _wire(message)
                    if retire is not None and len(raw) > 1 << 20:
                        raise ValueError("native MCP complete reply exceeds bound")
                    write(raw)
                except Exception as error:
                    failures.append(error)
            if failures:
                finish()
        self.send = send
        def complete(owned):
            try:
                send(self._wait(owned))
            except Exception as error:
                failures.append(error)
                finish()
        try:
            for frame in messages:
                if ended.is_set():
                    break
                if retire is not None and (not isinstance(frame, bytes) or len(frame) > 1 << 20):
                    raise ValueError("native MCP frame exceeds bound or is not bytes")
                owned = self._begin(frame)
                if owned is not None:
                    thread = threading.Thread(target=complete, args=(owned,), daemon=retire is not None)
                    thread.start()
                    if retire is None or drain:
                        workers.append(thread)
            if drain:
                for thread in workers:
                    thread.join()
        finally:
            if retire is not None:
                finish()
        if retire is None:
            for thread in workers:
                thread.join()
            self.registry.close()
        if failures:
            raise failures[0]


def serve(registry, name="appmodel", version="0"):
    Server(registry, name, version).serve()


def serve_owned_frames(registry, read_frame, write_frame, retire, **options):
    Server(registry, **options).serve_owned_frames(read_frame, write_frame, retire)


# Go ServeOwned's applications@3 values, and Announce's shared-interpreter refusal (ID-I1, FAC-M18).
_APPLICATIONS, _LEASE_MS, _RENEW_SECONDS, _CALL_SECONDS = "abstraction.facade/applications@3", 30000, 10, 5
_FRAME_LIMIT, _SCRIPT_HOST = 1 << 20, "script_host"
_SCRIPT_HOST_REMEDY = "run the application from its own interpreter copy or its own host built with the host kit (P-J10)"


def serve_owned(machine, application, version, declare, *, extensions=(), bounds=None, stdin=None, stdout=None, library=None):
    """Announce through the selected runtime's applications@3 owner, serve one
    core under the service-issued instance, renew its lease and withdraw on exit.

    declare(registry), when not None, declares the core's kinds, commands and
    contexts before it serves. The call performs no registration. A missing,
    forbidden or uncertain announcement refuses startup; it never fabricates an
    instance or retries a lost initial reply. A failed renewal retires the host.
    """
    import abstraction.facade as wire
    if machine is None:
        raise ValueError("owned host requires a selected native runtime")
    if declare is not None and not callable(declare):
        raise TypeError("declare is a callable or None")
    stdin, stdout = stdin or sys.stdin.buffer, stdout or sys.stdout.buffer
    binding = machine.resolve_service(_APPLICATIONS, scope=wire.Scope.LOCAL)

    def client():
        return native.ApplicationsClient(binding.with_waiting(deadline=time.monotonic() + _CALL_SECONDS))

    change = client().announce(native.new_idempotency_key(), wire.ApplicationPresence(
        application=application, lease_ms=_LEASE_MS, interfaces=[], contexts=[]))
    if change.outcome == wire.ApplicationOutcome.FORBIDDEN and change.reason == _SCRIPT_HOST:
        raise RuntimeError("native announcement: %s %s: %s" % (change.outcome, change.reason, _SCRIPT_HOST_REMEDY))
    if change.outcome != wire.ApplicationOutcome.APPLIED or not change.instance:
        raise RuntimeError("native announcement: %s %s" % (change.outcome, change.reason))
    instance, failures = change.instance, []
    try:
        registry = Registry(instance, extensions, bounds, library=library)
        if declare is not None:
            declare(registry)
        _serve_leased(registry, client, application, version, instance, stdin, stdout, failures)
    except BaseException as error:
        failures.insert(0, error)
    try:
        withdrawn = client().withdraw(application, instance)
        if withdrawn.outcome != wire.ApplicationOutcome.APPLIED:
            failures.append(RuntimeError("native withdrawal: %s" % withdrawn.reason))
    except Exception as error:
        failures.append(error)
    if failures:
        raise failures[0]


def _serve_leased(registry, client, application, version, instance, stdin, stdout, failures):
    import abstraction.facade as wire
    frames, stop = queue.Queue(), threading.Event()

    def halt():
        stop.set()
        frames.put(None)

    def reader():
        try:
            while not stop.is_set():
                line = stdin.readline(_FRAME_LIMIT + 2)
                if not line:
                    break
                frame = line[:-1] if line.endswith(b"\n") else line
                if frame.endswith(b"\r"):
                    frame = frame[:-1]
                if frame.strip():
                    frames.put(frame)
        except Exception as error:
            frames.put(error)
        frames.put(None)

    def read_frame():
        item = None if stop.is_set() else frames.get()
        if item is None:
            frames.put(None)
        if isinstance(item, Exception):
            raise item
        return item

    def write_frame(raw):
        stdout.write(raw + b"\n")
        stdout.flush()

    def renew():
        while not stop.wait(_RENEW_SECONDS):
            try:
                current = client().announce(native.new_idempotency_key(), wire.ApplicationPresence(
                    application=application, instance=instance, lease_ms=_LEASE_MS, interfaces=[], contexts=[]))
                if current.outcome != wire.ApplicationOutcome.APPLIED or current.instance != instance:
                    raise RuntimeError("native lease no longer current")
            except Exception as error:
                failures.append(error)
                halt()
                return

    threading.Thread(target=reader, daemon=True).start()
    renewal = threading.Thread(target=renew, daemon=True)
    renewal.start()
    try:
        Server(registry, application, version)._serve(iter(read_frame, None), write_frame, halt, drain=True)
    finally:
        halt()
        renewal.join()
        registry.close()
`

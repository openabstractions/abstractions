"""Run the IPC-D1 caller-budget vectors through native clients and a Unix listener."""

import argparse
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
import json
from pathlib import Path
from select import select
import socket
import struct
import subprocess
import sys
import tempfile
import time

ROOT = Path(__file__).resolve().parents[3]
IDENTITY = ROOT / "openabstractions-flat/abstraction-identity"
VECTORS = ROOT / "openabstractions-flat/abstraction-ipc/testdata/caller_budget.json"
sys.path.insert(0, str(IDENTITY / "py"))
from abstraction.ipc import CANCELLED, DISCONNECTED, FrameError, FrameTransport, Library, TIMEOUT  # noqa: E402
sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from workspace import DRY_RUN_HELP, dry_run_stop  # noqa: E402

# This watchdog bounds fixture startup and cleanup, independently of the call.
FIXTURE_BUDGET = 15
# Keep the peer silent past the retired five-second client fallback.
NO_BUDGET_HOLD_SECONDS = 6
# Observed Linux C++, Python and Rust calls completed 8–23 ms above their budget.
# Allow 250 ms for local dispatch, timer delivery and runner scheduling.
TIMEOUT_COMPLETION_MARGIN_MS = 250
HELLO = 0xBFFFFFFF
HELLO_TIMEOUT = 0xA0000001
SESSION = 0x80000000


def read_exact(connection, length):
    data = bytearray()
    while len(data) < length:
        part = connection.recv(length - len(data))
        if not part:
            raise RuntimeError("peer closed before its frame was complete")
        data.extend(part)
    return bytes(data)


def read_session_frame(connection, max_frame):
    hello, = struct.unpack("!I", read_exact(connection, 4))
    if hello != HELLO:
        raise RuntimeError(f"expected session hello, received 0x{hello:08x}")
    connection.sendall(struct.pack("!I", HELLO_TIMEOUT))
    header, = struct.unpack("!I", read_exact(connection, 4))
    length = header & 0x3FFFFFFF
    if header >> 30 != SESSION >> 30 or not 1 <= length <= max_frame:
        raise RuntimeError(f"invalid request header 0x{header:08x}")
    return read_exact(connection, length)


def capture_frame(listener, hold, *, max_frame=128, response=None):
    with listener.accept()[0] as connection:
        connection.settimeout(FIXTURE_BUDGET)
        frame = read_session_frame(connection, max_frame)
        if hold:
            if connection.recv(1):
                raise RuntimeError("timed-out request was replayed on the live session")
        else:
            reply = frame if response is None else response(frame)
            connection.sendall(struct.pack("!I", len(reply)) + reply)
        return frame.decode("ascii")


def external_client(command, endpoint, vector):
    caller_ms = vector["context_ms"]
    completed = subprocess.run(
        [*command, endpoint, str(vector["configured_ms"]), "none" if caller_ms is None else str(caller_ms)],
        check=True, capture_output=True, text=True, timeout=FIXTURE_BUDGET,
    )
    return completed.stdout.strip()


def python_client(library, endpoint, vector):
    start = time.monotonic()
    caller_ms = vector["context_ms"]
    deadline = None if caller_ms is None else start + caller_ms / 1000
    transport = FrameTransport(Library(library), endpoint, sessions=True,
                               timeout=vector["configured_ms"] / 1000, deadline=deadline)
    try:
        reply = transport._exchange_frame_timed(b"{}", b'{"timeout_ms":', b"}")
    except FrameError as error:
        return f"error {error.status} {int((time.monotonic() - start) * 1000)}"
    return "reply " + reply.decode("ascii")


def verify_timeout(result, expected_ms):
    kind, code, elapsed_ms = result.split()
    latest = expected_ms + TIMEOUT_COMPLETION_MARGIN_MS
    # The probes report whole milliseconds, rounded down.
    if kind != "error" or int(code) != TIMEOUT or not expected_ms - 1 <= int(elapsed_ms) <= latest:
        raise RuntimeError(f"expected timeout at {expected_ms} ms within {TIMEOUT_COMPLETION_MARGIN_MS} ms, observed {result}")


def verify(client, vector, endpoint):
    hold = vector["timeout_at_ms"]
    with socket.socket(socket.AF_UNIX) as listener, ThreadPoolExecutor(max_workers=1) as waiter:
        listener.bind(endpoint)
        listener.listen(1)
        listener.settimeout(FIXTURE_BUDGET)
        future = waiter.submit(capture_frame, listener, hold is not None)
        result = client(endpoint, vector)
        frame = future.result()
    sent = json.loads(frame)
    expected_min = vector["min_remaining_exclusive_ms"]
    expected_max = vector["max_remaining_inclusive_ms"]
    if expected_min is None:
        if sent != {}:
            raise RuntimeError(f"unbudgeted request supplied members: {frame}")
    elif set(sent) != {"timeout_ms"} or not expected_min < sent["timeout_ms"] <= expected_max:
        raise RuntimeError(f"expected timeout_ms in ({expected_min}, {expected_max}], received {frame}")
    if hold is None:
        if result != f"reply {frame}":
            raise RuntimeError(f"request did not return its echo: {result}")
    else:
        verify_timeout(result, hold)
    return f"{frame} → {result}"


def rust_facade_resolution_reply(frame, endpoint, caller_ms):
    request = json.loads(frame)
    service = "abstraction.facade/resolver@1"
    contract = "abstraction.facade/endpoint@1"
    if (request.get("version"), request.get("service"), request.get("method")) != (1, service, "Resolve"):
        raise RuntimeError(f"expected generated Resolve request, received {request}")
    if request.get("arguments", {}).get("request") != {
            "capability": "abstraction.facade", "contracts": [contract], "guarantees": [], "scope": "local"}:
        raise RuntimeError(f"invalid Resolve arguments: {request}")
    if caller_ms is None:
        if "timeout_ms" in request:
            raise RuntimeError(f"Resolve without a caller deadline sent a budget: {request}")
    elif not caller_ms - 1000 < request.get("timeout_ms", 0) <= caller_ms:
        raise RuntimeError(f"Resolve did not carry the remaining caller deadline: {request}")
    return json.dumps({
        "version": 1, "service": service, "method": "Resolve", "ok": True,
        "payload": {"value": {"status": "resolved", "reference": {
            "provider": "fixture", "capability": "abstraction.facade", "contract": contract,
            "guarantees": [], "scope": "local", "transport": "oa-framed-local@1", "endpoint": endpoint,
        }}},
    }).encode("ascii")


@contextmanager
def rust_facade_resolver(resolver, endpoint, caller_ms):
    def resolve(frame):
        return rust_facade_resolution_reply(frame, endpoint, caller_ms)

    with socket.socket(socket.AF_UNIX) as listener, ThreadPoolExecutor(max_workers=1) as waiter:
        listener.bind(resolver)
        listener.listen(1)
        listener.settimeout(FIXTURE_BUDGET)
        future = waiter.submit(capture_frame, listener, False, max_frame=4096, response=resolve)
        yield
        future.result()


def verify_rust_facade(command, vector, resolver, endpoint):
    with rust_facade_resolver(resolver, endpoint, vector["context_ms"]):
        return verify(lambda target, row: external_client([command, "--facade", resolver], target, row),
                      vector, endpoint)


def verify_rust_facade_control(command, resolver, endpoint, control, expected):
    with rust_facade_resolver(resolver, endpoint, None), socket.socket(socket.AF_UNIX) as provider:
        provider.bind(endpoint)
        provider.listen(1)
        provider.settimeout(FIXTURE_BUDGET)
        argv = [command, "--facade-control", resolver, control, endpoint, "0", "none"]
        with subprocess.Popen(argv, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                              stderr=subprocess.PIPE, text=True) as client:
            try:
                with provider.accept()[0] as connection:
                    connection.settimeout(FIXTURE_BUDGET)
                    frame = read_session_frame(connection, 128)
                    if json.loads(frame) != {}:
                        raise RuntimeError(f"held unbudgeted request sent a budget: {frame}")
                    readable, _, _ = select([connection], [], [], NO_BUDGET_HOLD_SECONDS)
                    if readable or client.poll() is not None:
                        raise RuntimeError("the call ended or sent more data before the control event")
                    if control == "cancel":
                        client.stdin.write("c")
                        client.stdin.flush()
                        if connection.recv(1):
                            raise RuntimeError("cancelled call sent more data")
                    else:
                        connection.shutdown(socket.SHUT_RDWR)
                stdout, stderr = client.communicate(timeout=FIXTURE_BUDGET)
            finally:
                if client.poll() is None:
                    client.kill()
                    client.communicate()
        result = stdout.strip()
        fields = result.split()
        if client.returncode or len(fields) != 3 or fields[:2] != ["error", str(expected)]:
            raise RuntimeError(f"{control} returned {result!r}: {stderr.strip()}")
        if select([provider], [], [], 0)[0]:
            raise RuntimeError("the terminal event replayed the request on another connection")
    return result


def main():
    arguments = argparse.ArgumentParser(description=__doc__)
    arguments.add_argument("--dry-run", action="store_true", help=DRY_RUN_HELP)
    arguments.add_argument("--native-library", type=Path)
    arguments.add_argument("--cpp-client", type=Path)
    arguments.add_argument("--rust-client", type=Path)
    args = arguments.parse_args()
    if args.dry_run:
        dry_run_stop("ipc_budget", args)
    missing = [name for name in ("native_library", "cpp_client", "rust_client") if getattr(args, name) is None]
    if missing:
        arguments.error("the following arguments are required: " +
                        ", ".join("--" + name.replace("_", "-") for name in missing))
    if not sys.platform.startswith(("linux", "darwin")):
        arguments.error("run the Unix listener with POSIX native clients")
    clients = {
        "C++": lambda endpoint, vector: external_client([str(args.cpp_client.resolve()), "budget-vector"], endpoint, vector),
        "Python": lambda endpoint, vector: python_client(args.native_library.resolve(), endpoint, vector),
        "Rust": lambda endpoint, vector: external_client([str(args.rust_client.resolve())], endpoint, vector),
    }
    vectors = json.loads(VECTORS.read_text(encoding="utf-8"))
    with tempfile.TemporaryDirectory(prefix="oa-ib-") as folder:
        for index, (language, client) in enumerate(clients.items()):
            for number, vector in enumerate(vectors):
                endpoint = str(Path(folder) / f"{index}-{number}")
                result = verify(client, vector, endpoint)
                print(f"{language} {vector['name']} {result}", flush=True)
        for number, vector in enumerate(vectors):
            resolver = str(Path(folder) / f"resolver-{number}")
            endpoint = str(Path(folder) / f"resolved-{number}")
            result = verify_rust_facade(str(args.rust_client.resolve()), vector, resolver, endpoint)
            print(f"Rust facade {vector['name']} {result}", flush=True)
        for control, expected in (("cancel", CANCELLED), ("eof", DISCONNECTED)):
            resolver = str(Path(folder) / f"resolver-{control}")
            endpoint = str(Path(folder) / f"resolved-{control}")
            result = verify_rust_facade_control(str(args.rust_client.resolve()), resolver, endpoint, control, expected)
            print(f"Rust facade no_budget_{control} {result}", flush=True)


if __name__ == "__main__":
    main()

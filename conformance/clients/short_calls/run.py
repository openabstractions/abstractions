"""Run the shared short-call cases in Go, JavaScript, C++, Python and Rust against one Go stand-in.

--run builds the Go stand-in (fixture/cmd/short-call-standin), which serves the
generated chat@4, image@2, speech@1, transcription@1, embed@1 and asks permission@1 dispatchers, and one consumer per
language. For each language it starts the stand-in at a private endpoint, runs
the consumer over the cases of
openabstractions-flat/abstraction-inference/testdata/short-calls.json, and
judges the consumer's CASE lines and the stand-in's SERVED lines against each
case's expect, served and unserved (the cases file's "about" says how). The
stand-in takes a request longer than one frame in parts; a case with
before_parts runs again against it as a 0.9.0 receiver, which takes none. It
prints PASS or FAIL per language and case, and exits 1 when any case fails.

Consumers: go (listen.FrameClient), javascript (the Node-API addon over the
shared abstraction_ipc library), cpp (abstraction_ipc's FrameTransport), python
(the shared library) and rust (a facade Binding on abstraction-facade-native).

On Windows the C++ consumer, the shared library and the Node addon certify MSVC:
run from a vcvars64 developer environment. The Node addon needs Node headers
and node.lib in --node-sdk (python js_services/run.py --run fetches them once);
this runner fetches nothing. Build trees stay under .build/.
"""
import argparse
import json
import os
import queue
import subprocess
import sys
import threading
import time
from contextlib import ExitStack
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent))
from workspace import (ROOT, environment, cmake_for, certify_compiler, build_root, build_tree, layer, resolved_executable,
                       fixture_endpoints, source_revision, dry_run_stop, DRY_RUN_HELP, KEEP_HELP, CMAKE_BUILD_TYPE_RELEASE)

LANGUAGES = ("go", "javascript", "cpp", "python", "rust")
CASES = layer("abstraction-inference") / "testdata" / "short-calls.json"
EXE = ".exe" if os.name == "nt" else ""
# A cancel a short call sends after it has returned reaches the stand-in a
# moment later; the runner waits this long for every expected SERVED line.
SERVED_WAIT_S = 5.0

p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
p.add_argument("--run", action="store_true", help="build the stand-in and consumers and judge every case in every language")
p.add_argument("--language", action="append", choices=LANGUAGES, help="run only this language (repeatable); default all five")
p.add_argument("--node", default="node", help="Node.js executable")
p.add_argument("--node-sdk", type=Path, default=ROOT / ".build" / "node-sdk", help="node-gyp devdir holding <version>/include/node (and <version>/x64/node.lib on Windows); elsewhere Node's own include/node serves when it is absent")
p.add_argument("--cmake", help="CMake executable (Windows: Visual Studio's, from a vcvars64 environment)")
p.add_argument("--keep", metavar="DIR", help=KEEP_HELP)
p.add_argument("--dry-run", action="store_true", help=DRY_RUN_HELP)
a = p.parse_args()
if not (a.run or a.dry_run):
    p.print_help()
    raise SystemExit(0)
source_revision()
if a.dry_run:
    dry_run_stop("short_calls", a)
languages = a.language or list(LANGUAGES)
cases = json.loads(CASES.read_text(encoding="utf-8"))["cases"]


def judge(case, observed, served):
    """The reasons case failed, empty when it held."""
    wrong = []
    for key, want in case.get("expect", {}).items():
        got = observed.get(key)
        if key == "cause":
            missing = [w for w in want if w not in str(got or "")]
            if missing:
                wrong.append("cause %r lacks %s" % (got, ", ".join(missing)))
        elif got != want:
            wrong.append("%s is %r, expected %r" % (key, got, want))
    for line in case.get("served", []):
        if line not in served:
            wrong.append("the stand-in got no " + line)
    for line in case.get("unserved", []):
        if line in served:
            wrong.append("the stand-in got " + line)
    return wrong


def serve_and_run(language, mode, command, extra, chosen):
    """Starts the stand-in in mode at a private endpoint, runs the consumer
    command there, and returns its CASE observations by name, the stand-in's
    SERVED lines and its standard error."""
    with fixture_endpoints(["standin"], "sc%d%s%d" % (os.getpid(), language, len(mode))) as endpoints:
        endpoint = endpoints["standin"]
        server = subprocess.Popen([str(standin), *mode, str(CASES), endpoint], cwd=build, env=env, stdin=subprocess.PIPE,
                                  stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, encoding="utf-8", errors="replace")
        lines = queue.Queue()
        threading.Thread(target=lambda: [lines.put(line.rstrip("\r\n")) for line in server.stdout], daemon=True).start()
        errors = []
        threading.Thread(target=lambda: errors.extend(server.stderr), daemon=True).start()
        served, observed = set(), {}
        try:
            line = lines.get(timeout=60)
            if line != "READY":
                raise RuntimeError("the stand-in printed " + repr(line) + " before READY")
            out = run([*command, endpoint], cwd=HERE, timeout=600, extra=extra)
            for row in out.splitlines():
                if row.startswith("CASE\t"):
                    _, name, body = row.split("\t", 2)
                    observed[name] = json.loads(body)
            wanted = {s for c in chosen for s in c.get("served", [])}
            until = time.monotonic() + SERVED_WAIT_S
            while not wanted <= served and time.monotonic() < until:
                try:
                    served.add(lines.get(timeout=0.1).removeprefix("SERVED "))
                except queue.Empty:
                    pass
            while True:
                try:
                    served.add(lines.get_nowait().removeprefix("SERVED "))
                except queue.Empty:
                    break
        finally:
            server.stdin.close()
            try:
                server.wait(timeout=10)
            except subprocess.TimeoutExpired:
                server.kill()
                server.wait()
    return observed, served, errors


def link_package(source, link):
    """Links link to the package folder source: a junction on Windows, a
    symlink elsewhere. False when link is already there."""
    if os.path.lexists(link):
        return False
    if os.name == "nt":
        import _winapi
        _winapi.CreateJunction(str(source), str(link))
    else:
        os.symlink(source, link, target_is_directory=True)
    return True


def unlink_package(link):
    """Removes a link link_package made, leaving its target."""
    if os.name == "nt":
        os.rmdir(link)
    else:
        os.unlink(link)


with ExitStack() as stack:
    build = stack.enter_context(build_tree("short-calls-", a.keep, root=build_root(), ignore_cleanup_errors=True))
    env = environment(build)

    def run(args, cwd=ROOT, timeout=1800, extra=None):
        result = subprocess.run([str(x) for x in args], cwd=cwd, env=dict(env, **(extra or {})), capture_output=True,
                                text=True, encoding="utf-8", errors="replace", timeout=timeout)
        if result.returncode:
            raise RuntimeError(" ".join(map(str, args)) + "\n" + result.stdout + result.stderr)
        return result.stdout

    fixture = HERE.parent / "fixture"
    standin = build / ("short-call-standin" + EXE)
    run(["go", "build", "-buildvcs=false", "-o", standin, "./cmd/short-call-standin"], cwd=fixture)
    # Each pass is the stand-in's mode and the cases it judges there: every
    # case against a receiver of requests in parts, and the cases with
    # before_parts again against a 0.9.0 receiver.
    passes = [("", [], cases), (" (0.9.0 receiver)", ["--before-parts"],
                                [{**c, "served": [], "unserved": [], **c["before_parts"]} for c in cases if "before_parts" in c])]
    files = []
    for n, (_, _, chosen) in enumerate(passes):
        json_file, table = build / ("cases-%d.json" % n), build / ("cases-%d.tsv" % n)
        json_file.write_text(json.dumps({"cases": chosen}), encoding="utf-8")
        with open(table, "w", encoding="utf-8", newline="\n") as f:
            for c in chosen:
                f.write("\t".join([c["name"], c["call"], c["model"], c.get("text", ""), str(c.get("text_bytes", 0)),
                                   "\x1f".join(c.get("inputs", [])), str(c.get("cancel_after_ms", 0))]) + "\n")
        files.append({"json": json_file, "tsv": table})
    consumers = {}
    if "go" in languages:
        exe = build / ("short-call-consumer" + EXE)
        run(["go", "build", "-buildvcs=false", "-o", exe, "./cmd/short-call-consumer"], cwd=fixture)
        consumers["go"] = ([exe], {}, "json")
    native = {"javascript", "cpp", "python", "rust"} & set(languages)
    cmake = cmake_for(env, a.cmake) if native else None
    ipc = layer("abstraction-identity") / "cpp"
    release = [CMAKE_BUILD_TYPE_RELEASE, "-DABSTRACTION_IPC_BUILD_TESTS=OFF"]
    if {"javascript", "rust"} & set(languages):
        run([cmake, "-S", ipc, "-B", build / "ipc-static", "-DBUILD_SHARED_LIBS=OFF", "-DCMAKE_INSTALL_PREFIX=" + str(build / "static"), *release])
        certify_compiler(build / "ipc-static")
        run([cmake, "--build", build / "ipc-static", "--config", "Release"])
        run([cmake, "--install", build / "ipc-static", "--config", "Release"])
    if "python" in languages:
        run([cmake, "-S", ipc, "-B", build / "ipc-shared", "-DBUILD_SHARED_LIBS=ON", "-DCMAKE_INSTALL_PREFIX=" + str(build / "shared"), *release])
        certify_compiler(build / "ipc-shared")
        run([cmake, "--build", build / "ipc-shared", "--config", "Release"])
        run([cmake, "--install", build / "ipc-shared", "--config", "Release"])
        shared = build / "shared" / ("bin/abstraction_ipc.dll" if os.name == "nt" else
                                     "lib/libabstraction_ipc.dylib" if sys.platform == "darwin" else "lib/libabstraction_ipc.so")
        consumers["python"] = ([sys.executable, HERE / "consumer.py"], {
            "ABSTRACTION_IPC_LIBRARY": str(shared.resolve()),
            "PYTHONPATH": os.pathsep.join(str(layer(name) / "py") for name in ("abstraction-identity", "abstraction-rights", "abstraction-job", "abstraction-inference", "abstraction-asks")),
        }, "json")
    if "cpp" in languages:
        run([cmake, "-S", HERE, "-B", build / "cpp", CMAKE_BUILD_TYPE_RELEASE, "-DABSTRACTION_IPC_BUILD_TESTS=OFF"])
        certify_compiler(build / "cpp")
        run([cmake, "--build", build / "cpp", "--config", "Release", "--target", "short_call_consumer"])
        exe = build / "cpp" / "Release" / ("short_call_consumer" + EXE)
        consumers["cpp"] = ([exe if exe.is_file() else build / "cpp" / ("short_call_consumer" + EXE)], {}, "tsv")
    if "rust" in languages:
        run(["cargo", "build", "--offline", "--release", "--manifest-path", HERE / "rust" / "Cargo.toml"],
            extra={"OA_IPC_PREFIX": str((build / "static").resolve()), "CARGO_TARGET_DIR": str(build / "rust-target")})
        consumers["rust"] = ([build / "rust-target" / "release" / ("short-call-consumer" + EXE)], {}, "tsv")
    if "javascript" in languages:
        node = resolved_executable(a.node)
        version = subprocess.check_output([str(node), "--version"], text=True).strip().lstrip("v")
        headers = a.node_sdk.resolve() / version / "include" / "node"
        if not (headers / "node_api.h").is_file() and os.name != "nt":
            # Elsewhere Node installs its own headers beside its bin folder.
            headers = Path(node).resolve().parent.parent / "include" / "node"
        library = a.node_sdk.resolve() / version / "x64" / "node.lib" if os.name == "nt" else None
        if not (headers / "node_api.h").is_file() or (library is not None and not library.is_file()):
            raise SystemExit("javascript needs Node " + version + " headers in " + str(a.node_sdk) + "; run python js_services/run.py --run once")
        addon_src = layer("abstraction-identity") / "javascript"
        run([cmake, "-S", addon_src, "-B", build / "addon", "-DCMAKE_PREFIX_PATH=" + str(build / "static"), "-DNODE_INCLUDE_DIR=" + str(headers),
             *(["-DNODE_IMPORT_LIBRARY=" + str(library)] if library else []), CMAKE_BUILD_TYPE_RELEASE])
        certify_compiler(build / "addon")
        run([cmake, "--build", build / "addon", "--config", "Release"])
        run([cmake, "--install", build / "addon", "--config", "Release", "--prefix", build / "addon-package"])
        found = sorted((build / "addon-package").rglob("*.node"))
        if len(found) != 1:
            raise RuntimeError("expected one installed .node addon, found " + str(found))
        # The consumer imports the packages by name: a node_modules beside its
        # copy links each package to its source folder. The links go before
        # the build tree does, so no removal walks into the sources.
        scope = build / "js" / "node_modules" / "@openabstractions"
        scope.mkdir(parents=True)
        links = []
        stack.callback(lambda: [unlink_package(link) for link in links])
        for package in sorted(layer("abstraction-inference").parent.glob("abstraction-*/javascript/package.json")):
            name = json.loads(package.read_text(encoding="utf-8")).get("name", "")
            if name.startswith("@openabstractions/") and name.count("/") == 1:
                link = scope / name.split("/", 1)[1]
                if link_package(package.parent, link):
                    links.append(link)
        script = build / "js" / "consumer.mjs"
        script.write_bytes((HERE / "consumer.mjs").read_bytes())
        consumers["javascript"] = ([node, "--preserve-symlinks", "--preserve-symlinks-main", script], {"ABSTRACTION_IPC_NODE": str(found[0].resolve())}, "json")

    failures, judged = 0, 0
    for language in languages:
        command, extra, kind = consumers[language]
        for n, (label, mode, chosen) in enumerate(passes):
            if not chosen:
                continue
            observed, served, errors = serve_and_run(language, mode, command + [files[n][kind]], extra, chosen)
            for case in chosen:
                judged += 1
                name = case["name"] + label
                if case["name"] not in observed:
                    print("FAIL", language, name + ": the consumer printed no CASE line", flush=True)
                    failures += 1
                    continue
                wrong = judge(case, observed[case["name"]], served)
                if wrong:
                    failures += 1
                    print("FAIL", language, name + ":", "; ".join(wrong), "(observed " + json.dumps(observed[case["name"]], sort_keys=True)[:400] + ")", flush=True)
                else:
                    print("PASS", language, name, flush=True)
            if errors:
                print("stand-in stderr for", language + label + ":", "".join(errors)[:2000], flush=True)
    if failures:
        raise SystemExit("FAIL %d case(s) of %d in %s" % (failures, judged, ", ".join(languages)))
    print("PASS short-call cases: %d runs of %d cases in %s" % (judged, len(cases), ", ".join(languages)))

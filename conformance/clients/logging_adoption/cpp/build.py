"""The C++ logging-adoption program for the cross-language runner.

build(build_dir, env) installs a source-derived aggregate facade SDK under
build_dir (static abstraction_ipc, no installed package found by CMake),
builds main.cpp against it with C++23 and returns the argv prefix
[logging_adoption_cpp]; the runner appends "write <endpoint>" or
"crash <endpoint>". On Windows it certifies MSVC: when env is no vcvars64
developer environment, build() takes one from Visual Studio's vcvars64.bat
(VCVARS names another) for the build alone. Builds use --parallel 2.

env(base) returns base without ABSTRACTION_RUNTIME_ENDPOINT and
ABSTRACTION_LOG_ENDPOINT: the program binds only the endpoint it is given.
"""
import os
import pathlib
import subprocess
import sys

HERE = pathlib.Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parents[1]))
from workspace import ROOT, certify_compiler, cmake_for, msvc_ninja_arguments  # noqa: E402

FLAT = ROOT / "openabstractions-flat"
VCVARS = r"C:\Program Files\Microsoft Visual Studio\18\Community\VC\Auxiliary\Build\vcvars64.bat"
# As conformance/clients/sdk.py: no installed OA package stands in for source.
SDK_FLAGS = ["-DBUILD_SHARED_LIBS=OFF", "-DABSTRACTION_IPC_BUILD_TESTS=OFF", "-DCMAKE_BUILD_TYPE=Release"] + [
    "-DCMAKE_DISABLE_FIND_PACKAGE_abstraction_" + name + "=TRUE"
    for name in ("logging", "config", "router", "model", "download_request", "ipc", "job_acceptance")]


def _developer_environment(base, work):
    """base plus the variables vcvars64.bat sets."""
    vcvars = base.get("VCVARS") or VCVARS
    script = work / "vcvars.cmd"
    script.write_text('@echo off\r\ncall "' + vcvars + '" >nul\r\nif errorlevel 1 exit /b %errorlevel%\r\nset\r\n',
                      encoding="utf-8")
    result = subprocess.run(["cmd", "/d", "/c", str(script)], env=base, capture_output=True, text=True, timeout=120)
    if result.returncode:
        raise RuntimeError("vcvars64 failed: " + (result.stderr or result.stdout))
    # Windows names are case-insensitive: one key per name, as vcvars spells it.
    out = {name.upper(): (name, value) for name, value in base.items()}
    for line in result.stdout.splitlines():
        name, sep, value = line.partition("=")
        if sep and name:
            out[name.upper()] = (name, value)
    return dict(out.values())


def _run(args, env, cwd):
    result = subprocess.run([str(a) for a in args], env=env, cwd=cwd, capture_output=True, text=True,
                            encoding="utf-8", errors="replace", timeout=1800)
    if result.returncode:
        raise RuntimeError(" ".join(str(a) for a in args) + " failed:\n" + result.stdout + result.stderr)


def build(build_dir: pathlib.Path, env: dict) -> list:
    build_dir = pathlib.Path(build_dir).resolve()
    build_dir.mkdir(parents=True, exist_ok=True)
    tools = dict(env)
    if os.name == "nt" and not tools.get("VCINSTALLDIR"):
        tools = _developer_environment(tools, build_dir)
    cmake = cmake_for(tools)
    generator = msvc_ninja_arguments(cmake) if os.name == "nt" else []
    native, prefix, app = build_dir / "sdk-build", build_dir / "sdk", build_dir / "app"
    _run([cmake, "-S", FLAT / "abstraction-facade" / "cpp", "-B", native, *generator, *SDK_FLAGS], tools, build_dir)
    certify_compiler(native)
    _run([cmake, "--build", native, "--config", "Release", "--parallel", "2"], tools, build_dir)
    _run([cmake, "--install", native, "--config", "Release", "--prefix", prefix], tools, build_dir)
    _run([cmake, "-S", HERE, "-B", app, *generator, "-DCMAKE_BUILD_TYPE=Release",
          "-DCMAKE_PREFIX_PATH=" + str(prefix)], tools, build_dir)
    certify_compiler(app)
    _run([cmake, "--build", app, "--config", "Release", "--parallel", "2"], tools, build_dir)
    name = "logging_adoption_cpp" + (".exe" if os.name == "nt" else "")
    for exe in (app / name, app / "Release" / name):
        if exe.is_file():
            return [str(exe)]
    raise RuntimeError("logging_adoption_cpp was not built under " + str(app))


def env(base: dict) -> dict:
    out = dict(base)
    for name in ("ABSTRACTION_RUNTIME_ENDPOINT", "ABSTRACTION_LOG_ENDPOINT"):
        out.pop(name, None)
    return out

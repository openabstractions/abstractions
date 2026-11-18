"""The Python logging-adoption program for the cross-language runner.

build(build_dir, env) returns the argv prefix [python, -B, program.py]; the
runner appends "write <endpoint>" or "crash <endpoint>". The program needs no
build. It needs the shared abstraction_ipc library: when env names none in
ABSTRACTION_IPC_LIBRARY, build() builds it from abstraction-identity/cpp under
build_dir with CMake and sets ABSTRACTION_IPC_LIBRARY in env.

env(base) returns base with PYTHONPATH holding the identity, facade and logging
Python sources ahead of any earlier entries, and ABSTRACTION_IPC_LIBRARY when
build() built the library.
"""
import os
import pathlib
import subprocess
import sys

HERE = pathlib.Path(__file__).resolve().parent
FLAT = HERE.parents[3] / "openabstractions-flat"
LAYERS = ("abstraction-identity", "abstraction-facade", "abstraction-logging")
_built = {}


def _library(build_dir, env):
    cmake = env.get("CMAKE", "cmake")
    source, work, installed = FLAT / "abstraction-identity" / "cpp", build_dir / "ipc-shared", build_dir / "ipc"
    for args in ([cmake, "-S", source, "-B", work, "-DBUILD_SHARED_LIBS=ON", "-DABSTRACTION_IPC_BUILD_TESTS=OFF",
                  "-DCMAKE_INSTALL_PREFIX=" + str(installed), "-DCMAKE_BUILD_TYPE=Release"],
                 [cmake, "--build", work, "--config", "Release"],
                 [cmake, "--install", work, "--config", "Release"]):
        subprocess.run([str(a) for a in args], env=env, check=True, capture_output=True, timeout=900)
    library = installed / ("bin/abstraction_ipc.dll" if os.name == "nt" else "lib/libabstraction_ipc.so")
    if not library.is_file():
        raise RuntimeError("the shared abstraction_ipc library was not installed at " + str(library))
    return str(library.resolve())


def build(build_dir: pathlib.Path, env: dict) -> list:
    if not env.get("ABSTRACTION_IPC_LIBRARY"):
        if "library" not in _built:
            _built["library"] = _library(pathlib.Path(build_dir), env)
        env["ABSTRACTION_IPC_LIBRARY"] = _built["library"]
    return [sys.executable, "-B", str(HERE / "program.py")]


def env(base: dict) -> dict:
    out = dict(base)
    paths = [str(FLAT / name / "py") for name in LAYERS]
    if out.get("PYTHONPATH"):
        paths.append(out["PYTHONPATH"])
    out["PYTHONPATH"] = os.pathsep.join(paths)
    if not out.get("ABSTRACTION_IPC_LIBRARY") and "library" in _built:
        out["ABSTRACTION_IPC_LIBRARY"] = _built["library"]
    return out

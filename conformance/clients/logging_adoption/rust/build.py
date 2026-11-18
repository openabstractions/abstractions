"""Build the Rust logging adoption program for the cross-language runner.

The Rust facade links the static abstraction_ipc library through
abstraction-facade-native. build() uses the static prefix OA_IPC_PREFIX names
when it holds the library, and otherwise builds one under build_dir with
Visual Studio's CMake on Windows (a vcvars64 environment) or CMake elsewhere.
"""
import os
import subprocess
import sys
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent.parent))
from workspace import cmake_for, layer  # noqa: E402

STATIC_LIBRARY = 'abstraction_ipc.lib' if os.name == 'nt' else 'libabstraction_ipc.a'
PROGRAM = 'logging-adoption-rust' + ('.exe' if os.name == 'nt' else '')


def env(base: dict) -> dict:
    """The program needs no environment of its own."""
    return dict(base)


def build(build_dir: Path, env: dict) -> list[str]:
    """Build the program under build_dir and return its argv prefix."""
    build_dir = Path(build_dir).resolve()
    env = dict(env)
    prefix = Path(env['OA_IPC_PREFIX']) if env.get('OA_IPC_PREFIX') else None
    if prefix is None or not (prefix / 'lib' / STATIC_LIBRARY).is_file():
        prefix = build_dir / 'ipc-static'
        native = build_dir / 'ipc-static-build'
        cmake = cmake_for(env)
        for args in (
            [cmake, '-S', layer('abstraction-identity') / 'cpp', '-B', native, '-DBUILD_SHARED_LIBS=OFF',
             '-DABSTRACTION_IPC_BUILD_TESTS=OFF', '-DCMAKE_INSTALL_PREFIX=' + str(prefix), '-DCMAKE_BUILD_TYPE=Release'],
            [cmake, '--build', native, '--config', 'Release'],
            [cmake, '--install', native, '--config', 'Release'],
        ):
            subprocess.run([str(a) for a in args], env=env, check=True, timeout=900)
    target = build_dir / 'rust-target'
    cargo_env = dict(env, OA_IPC_PREFIX=str(prefix), CARGO_TARGET_DIR=str(target))
    cargo_env.pop('OA_IPC_CHECK_ONLY', None)
    subprocess.run(['cargo', 'build', '--offline', '-j', '2', '--manifest-path', str(HERE / 'Cargo.toml')],
                   env=cargo_env, check=True, timeout=900)
    return [str(target / 'debug' / PROGRAM)]

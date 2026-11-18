"""The JavaScript logging-adoption program for the cross-language runner.

build(build_dir, env) returns the argv prefix [node, program.mjs]; the runner
appends "write <endpoint>" or "crash <endpoint>". The program needs no build
and no packages: it imports the facade sources and the test-only pipe
connector by path. env names the Node.js executable in OA_NODE, else node on
PATH.

env(base) returns base unchanged: the program needs no further variables.
"""
import pathlib
import shutil

HERE = pathlib.Path(__file__).resolve().parent


def build(build_dir: pathlib.Path, env: dict) -> list:
    node = env.get("OA_NODE") or shutil.which("node", path=env.get("PATH"))
    if not node:
        raise RuntimeError("no Node.js executable: set OA_NODE or put node on PATH")
    return [node, str(HERE / "program.mjs")]


def env(base: dict) -> dict:
    return dict(base)

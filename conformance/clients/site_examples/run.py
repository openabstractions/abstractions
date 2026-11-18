"""Run the website's and the READMEs' examples against an isolated runtime.

    python conformance/clients/site_examples/run.py [--language L ...] [--list]

scripts/site_examples_check.py builds every example as printed. This runner
runs the examples that carry <!-- run: NAME --> on the line before them. Each
example is written out byte for byte, with one substitution: the call that
finds the installed runtime is bound to the runtime this test serves. The
substitution is printed for every example, so that nobody reads more into a
pass than that. examples_test.go serves the runtime, runs each program and
checks what NAME promises in the runtime's own records.

NAME is one of SCENARIOS. A language whose toolchain this computer lacks is
printed as "not proven" and is never counted as run. Packages come in the form
a reader builds against from source: Go modules through the repository's
workspace, Python sources with the shared abstraction_ipc library, the
JavaScript package files, Rust crates by path and the C++ SDK installed with
CMake. No product is installed and no installed runtime is reached.
"""
import argparse
import json
import os
import re
import shutil
import subprocess
import sys
from pathlib import Path

HERE = Path(__file__).resolve().parent
CLIENTS = HERE.parent
ROOT = HERE.parents[2]
FLAT = ROOT / "openabstractions-flat"
sys.path.insert(0, str(CLIENTS))
sys.path.insert(0, str(ROOT / "scripts"))
from workspace import environment  # noqa: E402
import site_examples_check as site  # noqa: E402

BUILD = ROOT / ".build" / "site-examples"
LANGUAGES = ["go", "python", "javascript", "rust", "cpp"]
TOOLS = {"go": ["go"], "python": ["cmake"], "javascript": ["node"], "rust": ["cargo", "cmake"], "cpp": ["cmake"]}

# What each scenario's runtime check reads; examples_test.go holds the check.
SCENARIOS = {"logging": "the record 'worker started' with component=indexer reaches the runtime's log"}

ENDPOINT = "OA_EXAMPLE_ENDPOINT"
GO_SERVER = '''
func oaExampleServer() listen.ServerExpectation {
	who, err := identity.Self()
	if err != nil {
		panic(err)
	}
	return listen.ServerExpectation{Principal: who, Program: identity.CanonicalProgramPath(os.Getenv("OA_EXAMPLE_SERVER"))}
}
'''
FACADE_JS = (FLAT / "abstraction-facade" / "javascript" / "index.js").as_uri()
PIPE_JS = (CLIENTS / "js_services" / "pipe_connector.mjs").as_uri()

# (scenario, language): [(what the reader's line says, what the run binds)]. Each
# pattern must match exactly once.
SUBSTITUTIONS = {
    ("logging", "go"): [(r'logging\.Start\(("[^"]*")\)',
                         r'logging.StartWith(\1, os.Getenv("OA_EXAMPLE_ENDPOINT"), oaExampleServer())')],
    ("logging", "python"): [(r'\bstart\(("[^"]*")\)',
                             r'start(\1, machine=__import__("abstraction.facade.client", fromlist=["Machine"])'
                             r'.Machine(__import__("os").environ["OA_EXAMPLE_ENDPOINT"], timeout=10.0))')],
    ("logging", "javascript"): [(r"\bstart\(('[^']*')\)",
                                 r"start(\1, {machine: new (await import('" + FACADE_JS + r"')).Machine("
                                 r"process.env.OA_EXAMPLE_ENDPOINT, {connector: new (await import('" + PIPE_JS
                                 + r"')).PipeTestConnector(), timeout: 10000})})")],
    ("logging", "rust"): [(r'abstraction_facade_logging::start\(("[^"]*")\)',
                           r'abstraction_facade_logging::start_with(abstraction_facade_native::Machine::new('
                           r'std::env::var("OA_EXAMPLE_ENDPOINT")?.as_str()), \1)')],
    ("logging", "cpp"): [(r'start_logging\(("[^"]*")\)',
                          r'start_logging(abstraction::facade::ResolutionClient(std::getenv("OA_EXAMPLE_ENDPOINT")), \1)')],
}


def substitute(example):
    """The program text and the substitutions made, as (old line, new line)."""
    text, made = example.text, []
    for pattern, replacement in SUBSTITUTIONS[(example.run, example.language)]:
        found = list(re.finditer(pattern, text))
        if len(found) != 1:
            raise SystemExit(f"{example.label}: the run substitution {pattern!r} matches {len(found)} times, not once")
        new = re.sub(pattern, replacement, text)
        made.append((found[0].group(0), re.sub(pattern, replacement, found[0].group(0))))
        text = new
    if example.language == "go":
        text = go_imports(text, {"os": '"os"', "identity": '"github.com/openabstractions/abstraction-identity"',
                                 "listen": '"github.com/openabstractions/abstraction-identity/listen"'}) + GO_SERVER
    if example.language == "javascript":
        for name, (entry, _) in site.npm_packages().items():
            text = re.sub(r"""(['"])""" + re.escape(name) + r"""\1""", json.dumps(entry.as_uri()), text)
    return text, made


def go_imports(text, wanted):
    """text with each import in wanted that it lacks added to its import block."""
    specs = site.split_imports(text)[0]
    have = {p for _, p in specs}
    lines = [f"\t{v}" if v.strip('"').rsplit("/", 1)[-1] == k else f"\t{k} {v}"
             for k, v in wanted.items() if v.strip('"') not in have]
    return text.replace("import (\n", "import (\n" + "".join(l + "\n" for l in lines), 1)


def go_build(examples, work, env):
    """Each Go example as its own package in a scratch module, in a workspace made
    with the go work commands from the repository's own (site_examples_check)."""
    scratch = work / "scratch"
    if scratch.exists():
        shutil.rmtree(scratch)
    workspace = site.GoWorkspace(scratch)
    required = set()
    for i, (_, text) in enumerate(examples):
        (workspace.mod_dir / f"e{i}").mkdir()
        (workspace.mod_dir / f"e{i}" / "main.go").write_text(text, encoding="utf-8", newline="\n")
        for _, path in site.split_imports(text)[0]:
            module = site.goreadme.resolve_module_for_import(path, workspace.modpath_to_dir)
            if module:
                required.add(module)
    (workspace.mod_dir / "go.mod").write_text("module siteexamples\n\ngo 1.26.0\n\nrequire (\n" + "".join(
        f"\t{m} {workspace.version_map[m]}\n" for m in sorted(required) if m in workspace.version_map) + ")\n",
        encoding="utf-8", newline="\n")
    go_work, err = site.goreadme.build_workspace(workspace.scratch, workspace.mod_dir, workspace.workspace_dirs,
                                                 workspace.replaces, workspace.env)
    if err:
        raise RuntimeError(err)
    out = {}
    for i, (example, _) in enumerate(examples):
        exe = work / f"go-e{i}{'.exe' if os.name == 'nt' else ''}"
        subprocess.run(["go", "build", "-o", str(exe), f"./e{i}"], cwd=workspace.mod_dir,
                       env=dict(workspace.env, GOWORK=str(go_work)), check=True)
        out[example] = [str(exe)]
    return out


def python_build(examples, work, env):
    sys.path.insert(0, str(CLIENTS / "logging_adoption" / "python"))
    import build as python_adoption  # noqa: E402  (logging_adoption/python/build.py)
    python_adoption.build(work / "python", env)
    env.update(python_adoption.env(env))
    env["PYTHONPATH"] = os.pathsep.join([str(p) for p in sorted(FLAT.glob("*/py"))] + [env.get("PYTHONPATH", "")])
    out = {}
    for i, (example, text) in enumerate(examples):
        source = work / f"python-e{i}.py"
        source.write_text(text, encoding="utf-8")
        out[example] = [sys.executable, "-B", str(source)]
    sys.path.pop(0)
    return out


def javascript_build(examples, work, env):
    out = {}
    for i, (example, text) in enumerate(examples):
        source = work / f"javascript-e{i}.mjs"
        source.write_text(text, encoding="utf-8")
        out[example] = [shutil.which("node"), str(source)]
    return out


def rust_build(examples, work, env):
    spec = __import__("importlib.util").util.spec_from_file_location(
        "rust_adoption", CLIENTS / "logging_adoption" / "rust" / "build.py")
    rust_adoption = __import__("importlib.util").util.module_from_spec(spec)
    spec.loader.exec_module(rust_adoption)
    tools = dict(env)
    if os.name == "nt" and not tools.get("VCINSTALLDIR"):
        # The static IPC library and the Rust link need MSVC, as the C++ build does.
        spec = __import__("importlib.util").util.spec_from_file_location(
            "cpp_adoption_tools", CLIENTS / "logging_adoption" / "cpp" / "build.py")
        cpp_adoption = __import__("importlib.util").util.module_from_spec(spec)
        spec.loader.exec_module(cpp_adoption)
        tools = cpp_adoption._developer_environment(tools, work)
    out = {}
    for i, (example, text) in enumerate(examples):
        crate = work / f"rust-e{i}"
        (crate).mkdir(parents=True, exist_ok=True)
        (crate / "main.rs").write_text(text, encoding="utf-8")
        (crate / "Cargo.toml").write_text(
            '[package]\nname="logging-adoption-rust"\nversion="0.0.0"\nedition="2021"\n[dependencies]\n'
            f'abstraction-facade-native={{path={json.dumps((FLAT / "abstraction-facade" / "rust-native").as_posix())}}}\n'
            f'abstraction-facade-logging={{path={json.dumps((FLAT / "abstraction-facade" / "rust-logging").as_posix())}}}\n'
            '[[bin]]\nname="logging-adoption-rust"\npath="main.rs"\n[workspace]\n', encoding="utf-8")
        # The adoption fixture's build makes the static IPC library and builds
        # the crate in HERE; point it at this crate.
        rust_adoption.HERE = crate
        out[example] = rust_adoption.build(work / f"rust-build-{i}", tools)
        # Every later program links the static library this build made.
        tools.setdefault("OA_IPC_PREFIX", str((work / f"rust-build-{i}" / "ipc-static").resolve()))
    return out


def cpp_build(examples, work, env):
    spec = __import__("importlib.util").util.spec_from_file_location(
        "cpp_adoption", CLIENTS / "logging_adoption" / "cpp" / "build.py")
    cpp_adoption = __import__("importlib.util").util.module_from_spec(spec)
    spec.loader.exec_module(cpp_adoption)
    out = {}
    for i, (example, text) in enumerate(examples):
        app = work / f"cpp-e{i}"
        app.mkdir(parents=True, exist_ok=True)
        (app / "main.cpp").write_text(text, encoding="utf-8")
        (app / "CMakeLists.txt").write_text(
            "cmake_minimum_required(VERSION 3.16)\nproject(logging_adoption_cpp LANGUAGES CXX)\n"
            "find_package(abstraction_facade CONFIG REQUIRED)\nadd_executable(logging_adoption_cpp main.cpp)\n"
            "target_link_libraries(logging_adoption_cpp PRIVATE abstraction::facade_client)\n"
            "target_compile_features(logging_adoption_cpp PRIVATE cxx_std_17)\n", encoding="utf-8")
        cpp_adoption.HERE = app
        out[example] = cpp_adoption.build(work / f"cpp-build-{i}", cpp_adoption.env(dict(env)))
    return out


BUILDERS = {"go": go_build, "python": python_build, "javascript": javascript_build, "rust": rust_build,
            "cpp": cpp_build}


def run_examples():
    examples = [e for f in site.default_files() for e in site.examples_in(f) if getattr(e, "run", "")]
    for e in examples:
        if e.run not in SCENARIOS:
            raise SystemExit(f"{e.label}: <!-- run: {e.run} --> names no scenario in {sorted(SCENARIOS)}")
    return examples


def main(argv):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--language", action="append", choices=LANGUAGES, help="a language to run (default: all)")
    parser.add_argument("--list", action="store_true", help="print each example and its substitution, run nothing")
    args = parser.parse_args(argv)
    languages = args.language or LANGUAGES
    BUILD.mkdir(parents=True, exist_ok=True)
    env = environment(BUILD)
    plan, unproven, failed = {}, [], []
    for language in languages:
        chosen = [e for e in run_examples() if e.language == language]
        if not chosen:
            continue
        # Places that show the same program (a page and a README, or one
        # example source on several pages) build and run it once.
        texts, places = [], {}
        for example in chosen:
            text, made = substitute(example)
            print(f"run {example.label} ({example.run})")
            for old, new in made:
                print(f"    substitution: {old}\n               -> {new}")
            first = next((e for e, t in texts if t == text and e.run == example.run), None)
            if first is None:
                texts.append((example, text))
                places[example] = [example.label]
            else:
                places[first].append(example.label)
                print(f"    the same program as {first.label}")
        chosen = [e for e, _ in texts]
        missing = [t for t in TOOLS[language] if not shutil.which(t)]
        if missing:
            for example in chosen:
                unproven += places[example]
                print(f"not proven {' = '.join(places[example])}: no {', '.join(missing)} on this computer")
            continue
        if args.list:
            continue
        work = BUILD / language
        work.mkdir(parents=True, exist_ok=True)
        try:
            built = BUILDERS[language](texts, work, env)
        except (subprocess.CalledProcessError, RuntimeError, SystemExit) as error:
            output = getattr(error, "stderr", None) or getattr(error, "stdout", None) or ""
            for example in chosen:
                failed += places[example]
                print(f"FAIL {' = '.join(places[example])}: the {language} build failed: {error}\n{output}")
            continue
        for example in chosen:
            plan[" = ".join(places[example])] = {"argv": built[example], "scenario": example.run, "env": {
                k: v for k, v in env.items() if k in ("PYTHONPATH", "ABSTRACTION_IPC_LIBRARY")}}
    if args.list or not plan:
        print(f"{len(plan)} examples to run, {len(unproven)} not proven, {len(failed)} failed to build")
        return 1 if failed else 0
    plan_path = BUILD / "plan.json"
    plan_path.write_text(json.dumps(plan, indent=2), encoding="utf-8")
    result = subprocess.run(["go", "test", "-count=1", "-v", "-timeout", "15m", "examples_test.go"], cwd=HERE,
                            env=dict(env, OA_EXAMPLE_PLAN=str(plan_path)))
    print(f"{len(plan)} examples run, {len(unproven)} not proven, {len(failed)} failed to build")
    return result.returncode or (1 if failed else 0)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

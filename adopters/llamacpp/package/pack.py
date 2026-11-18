#!/usr/bin/env python3
"""Pack a built llama-oa-engine into an engine package folder.

usage: pack.py --work WORK --backend vulkan|hip PACKAGE [--vc-redist DIR]

WORK is build_native.py's work folder after `build --product engine`.
PACKAGE receives oa-engine.json, this folder's manifest with the one build of
backend, and the folder windows-x64-<backend> holding exactly that build's
files: the recipe's engine outputs, the backend's outputs and, for HIP, its
ROCm runtime with the gfx1151 kernel files. Each file is pinned by size and
SHA-256, the pins modelhost checks before it starts the program (provider kit
KIT-PK1). --vc-redist names the Visual C++ runtime folder
(Microsoft.VC145.CRT) the build deploys app-locally; the manifest records it
as the build's runtime.
"""
from __future__ import annotations

import argparse
import importlib.util
import json
import re
import shutil
import sys
from pathlib import Path, PurePosixPath

HERE = Path(__file__).resolve().parent
RECIPE = HERE.parent / "build_native.py"
TEMPLATE_PACK = HERE.parent.parent / "engine-template" / "pack.py"
CRT = ("msvcp140.dll", "vcruntime140.dll", "vcruntime140_1.dll")


def load(name: str, path: Path):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def build_files(work: Path, recipe, pin: dict, backend: str) -> list[str]:
    """The relative paths the backend's engine build holds, after checking
    that its bin folder holds exactly those programs and libraries."""
    engine = pin["oa_engine"]
    spec = engine["backends"][backend]
    folder = recipe.engine_build_dir(work, backend) / "bin"
    top = sorted(engine["outputs"] + spec["outputs"] + spec.get("runtime", {}).get("files", []))
    # The recipe's prompt check is built beside the engines and runs at the
    # build; the package leaves it out.
    present = sorted(p.name for p in folder.iterdir()
                     if p.is_file() and p.suffix.lower() in (".exe", ".dll") and p.name != engine["check"]["program"])
    if present != top:
        raise SystemExit("pack: the build's programs and libraries differ from the recipe: %s" % sorted(set(present) ^ set(top)))
    files = list(top)
    runtime = spec.get("runtime")
    if runtime:
        for kernels in runtime.get("kernel_folders", []):
            root = folder.joinpath(*PurePosixPath(kernels).parts)
            found = sorted(p.name for p in root.iterdir() if p.is_file()) if root.is_dir() else []
            if not found:
                raise SystemExit("pack: the HIP build carries no kernel files in " + kernels)
            files += [kernels + "/" + name for name in found]
    return files


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("package", type=Path)
    parser.add_argument("--work", required=True, type=Path)
    parser.add_argument("--backend", required=True, choices=("vulkan", "hip"))
    parser.add_argument("--manifest", type=Path, default=HERE / "oa-engine.json")
    parser.add_argument("--vc-redist", type=Path, help="the Microsoft.VC145.CRT folder to deploy beside the engine")
    args = parser.parse_args()

    recipe = load("llamacpp_build_native", RECIPE)
    template = load("engine_template_pack", TEMPLATE_PACK)
    pin = recipe.inputs()
    work = args.work.resolve()
    manifest = json.loads(args.manifest.read_text(encoding="utf-8"))
    builds = [b for b in manifest["builds"] if b["os"] == "windows" and b["arch"] == "x64" and b["backend"] == args.backend]
    if len(builds) != 1:
        print(f"pack: {args.manifest} has no one windows x64 {args.backend} build", file=sys.stderr)
        return 1
    build = builds[0]
    paths = build_files(work, recipe, pin, args.backend)
    if build["program"] not in paths or len(paths) > 128:
        print(f"pack: the {args.backend} build lacks {build['program']} or holds more than 128 files", file=sys.stderr)
        return 1
    source = recipe.engine_build_dir(work, args.backend) / "bin"
    folder = args.package / template.build_name(build)
    if folder.exists():
        shutil.rmtree(folder)
    folder.mkdir(parents=True)
    pinned = []
    for path in paths:
        target = folder.joinpath(*PurePosixPath(path).parts)
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(source.joinpath(*PurePosixPath(path).parts), target)
        size, digest = template.pin(target)
        pinned.append({"path": path, "size": size, "sha256": digest})
    build["files"] = pinned
    if args.vc_redist:
        crt = args.vc_redist.resolve()
        version = re.search(r"(\d+\.\d+\.\d+)", str(crt))
        runtime = []
        for name in CRT:
            shutil.copyfile(crt / name, folder / name)
            size, digest = template.pin(folder / name)
            runtime.append({"path": name, "size": size, "sha256": digest})
        build["runtime"] = {"name": "Microsoft Visual C++ 2015-2026 Redistributable (x64)",
                            "version": version.group(1) if version else pin["build"]["msvc"],
                            "folder": crt.name, "files": runtime}
    manifest["builds"] = [build]
    args.package.mkdir(parents=True, exist_ok=True)
    text = json.dumps(manifest, indent=2, ensure_ascii=False) + "\n"
    (args.package / "oa-engine.json").write_text(text, encoding="utf-8", newline="\n")
    print(f"pack: {template.build_name(build)}: {len(build['files'])} file(s) in {folder}")
    return 0


if __name__ == "__main__":
    sys.exit(main())

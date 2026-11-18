#!/usr/bin/env python3
"""Pack a built engine into an engine package folder.

usage: pack.py BUILT PACKAGE [--manifest oa-engine.json] [--build OS-ARCH-BACKEND]

BUILT is the folder the build script wrote. PACKAGE receives oa-engine.json
and one folder per packed build, named OS-ARCH-BACKEND, holding exactly that
build's files. The manifest's builds[].files lists the paths a build holds;
pack copies each from BUILT and writes its size and lower-case SHA-256, the
pins modelhost checks before it starts the program (provider kit KIT-PK1).
A build whose files are not all in BUILT is left out of the packed manifest;
--build names the one build to pack.
"""
from __future__ import annotations

import argparse
import hashlib
import json
import shutil
import sys
from pathlib import Path


def plain_name(path: str) -> bool:
    return bool(path) and path not in (".", "..") and not any(c in path for c in ("/", chr(92), ":", chr(0)))


def build_name(build: dict) -> str:
    return f"{build['os']}-{build['arch']}-{build['backend']}"


def pin(source: Path) -> tuple[int, str]:
    digest = hashlib.sha256()
    with source.open("rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            digest.update(chunk)
    return source.stat().st_size, digest.hexdigest()


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("built", type=Path)
    parser.add_argument("package", type=Path)
    parser.add_argument("--manifest", type=Path, default=Path(__file__).with_name("oa-engine.json"))
    parser.add_argument("--build", help="the one build to pack, as OS-ARCH-BACKEND")
    args = parser.parse_args()

    manifest = json.loads(args.manifest.read_text(encoding="utf-8"))
    packed = []
    for build in manifest["builds"]:
        name = build_name(build)
        if args.build and name != args.build:
            continue
        paths = [f["path"] for f in build["files"]]
        bad = [p for p in paths if not plain_name(p)]
        if bad:
            print(f"pack: {name} lists files outside its folder: {bad}", file=sys.stderr)
            return 1
        if build["program"] not in paths:
            print(f"pack: {name} does not list its program {build['program']}", file=sys.stderr)
            return 1
        missing = [p for p in paths if not (args.built / p).is_file()]
        if missing:
            if args.build:
                print(f"pack: {args.built} lacks {missing}", file=sys.stderr)
                return 1
            continue
        folder = args.package / name
        if folder.exists():
            shutil.rmtree(folder)
        folder.mkdir(parents=True)
        for f in build["files"]:
            shutil.copyfile(args.built / f["path"], folder / f["path"])
            f["size"], f["sha256"] = pin(folder / f["path"])
        packed.append(build)
    if not packed:
        print(f"pack: {args.built} holds no complete build of {args.manifest}", file=sys.stderr)
        return 1
    manifest["builds"] = packed
    args.package.mkdir(parents=True, exist_ok=True)
    text = json.dumps(manifest, indent=2, ensure_ascii=False) + "\n"
    (args.package / "oa-engine.json").write_text(text, encoding="utf-8", newline="\n")
    for build in packed:
        print(f"pack: {build_name(build)}: {len(build['files'])} file(s) in {args.package / build_name(build)}")
    return 0


if __name__ == "__main__":
    sys.exit(main())

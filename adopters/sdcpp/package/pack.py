#!/usr/bin/env python3
"""Build the OpenAbstractions for stable-diffusion.cpp package root with the shared pack tool.

usage: pack.py --bundle ZIP [--manifest JSON] [--os windows --arch x64] PACKAGE
       pack.py seal --signed PROGRAM --receipt signatures.json PACKAGE   (after signing: the signed program in, SHA256SUMS anew)

adopters/engine-template/pack.py does the work: it checks the ZIP against
the pins of manifest/oa-engine.json, builds the provider with that
manifest built in, and writes the root and its SHA256SUMS.
"""
from __future__ import annotations

import importlib.util
import sys
from pathlib import Path

HERE = Path(__file__).resolve().parent
# The shared tool in the source tree, in the engine's own repository's
# .installer, or beside a copy of this file in a folder of package roots.
SHARED = next((p for p in (HERE.parent.parent / "engine-template" / "pack.py", HERE.parent / ".installer" / "pack.py",
                           HERE / "engine-template" / "pack.py")
               if p.is_file()), HERE.parent.parent / "engine-template" / "pack.py")


def main(argv: list[str]) -> int:
    spec = importlib.util.spec_from_file_location("shared_pack", SHARED)
    shared = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(shared)
    if argv[:1] == ["seal"]:
        return shared.seal(argv[1:], receipt_required=True)
    return shared.root(["--example", str(HERE.parent)] + argv)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

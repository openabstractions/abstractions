#!/usr/bin/env python3
"""Fill the memory facts of manifest/models.json from the GGUF model files.

usage: gguf_facts.py --models DIR [--check] [MODELS_JSON]

For each offer whose file DIR holds (found by the file's name), the GGUF
header gives:

- max_context: <architecture>.context_length. A value the author wrote stays
  when it is smaller.
- resources.kv_bytes_per_token: the f16 cache of one token in every attention
  layer, from block_count, head_count_kv, key_length and value_length (and
  full_attention_interval for a hybrid model). A value the author wrote
  stays: the author writes the measured value where the engine keeps memory
  the header does not show, such as draft heads.

resources.base, the startup residual beyond the files and that cache, and
conversation_slots are the author's measured values; the header states
neither, and they stay as written.

An offer whose file DIR lacks keeps what the author wrote. --check fails when
the file would change. After a change, run the pack script and repin the
manifest's package_files.
"""
from __future__ import annotations

import argparse
import json
import struct
import sys
from pathlib import Path

HERE = Path(__file__).resolve().parent
MODELS = HERE.parent / "manifest" / "models.json"

_SCALARS = {0: "<B", 1: "<b", 2: "<H", 3: "<h", 4: "<I", 5: "<i", 6: "<f", 7: "<?", 10: "<Q", 11: "<q", 12: "<d"}
_STRING, _ARRAY = 8, 9


class _Reader:
    def __init__(self, file):
        self.file = file

    def take(self, fmt: str):
        size = struct.calcsize(fmt)
        data = self.file.read(size)
        if len(data) != size:
            raise ValueError("the GGUF header ends early")
        return struct.unpack(fmt, data)[0]

    def string(self) -> str:
        n = self.take("<Q")
        if n > 1 << 24:
            raise ValueError("a GGUF string is too long")
        return self.file.read(n).decode("utf-8")

    def value(self, kind: int):
        if kind in _SCALARS:
            return self.take(_SCALARS[kind])
        if kind == _STRING:
            return self.string()
        if kind == _ARRAY:
            item, n = self.take("<I"), self.take("<Q")
            if item in (_STRING, _ARRAY) or n > 1 << 16:
                for _ in range(n):
                    self.value(item)
                return None
            return [self.value(item) for _ in range(n)]
        raise ValueError("unknown GGUF value type %d" % kind)


def header(path: Path) -> dict:
    """The metadata keys of the GGUF file at path; long arrays read as None."""
    with path.open("rb") as file:
        r = _Reader(file)
        if file.read(4) != b"GGUF":
            raise ValueError("%s is not a GGUF file" % path)
        version = r.take("<I")
        if version < 2:
            raise ValueError("%s: GGUF version %d is too old" % (path, version))
        r.take("<Q")
        count = r.take("<Q")
        keys = {}
        for _ in range(count):
            key = r.string()
            keys[key] = r.value(r.take("<I"))
        return keys


def facts(keys: dict) -> dict:
    """max_context and kv_bytes_per_token as the header states them."""
    arch = keys.get("general.architecture")
    if not arch:
        return {}
    get = lambda name: keys.get(arch + "." + name)
    out = {}
    if isinstance(get("context_length"), int) and get("context_length") > 0:
        out["max_context"] = get("context_length")
    layers, heads = get("block_count"), get("attention.head_count")
    kv_heads = get("attention.head_count_kv")
    if kv_heads is None:
        kv_heads = heads
    if not isinstance(layers, int) or layers <= 0 or kv_heads is None:
        return out
    per_layer = kv_heads if isinstance(kv_heads, list) else [kv_heads] * layers
    embedding = get("embedding_length")
    head_heads = heads[0] if isinstance(heads, list) else heads
    default_dim = embedding // head_heads if isinstance(embedding, int) and head_heads else None
    key_dim, value_dim = get("attention.key_length") or default_dim, get("attention.value_length") or default_dim
    if not key_dim or not value_dim:
        return out
    interval = get("full_attention_interval")
    attention = [i for i in range(layers) if not interval or (i + 1) % interval == 0]
    kv = sum(2 * per_layer[i] * (key_dim + value_dim) for i in attention if i < len(per_layer))
    if kv > 0:
        out["kv_bytes_per_token"] = kv
    return out


def fill(document: dict, models: Path) -> dict:
    """document with each offer's facts filled from the file models holds."""
    for offer in document.get("offers", []):
        files = offer.get("files", [])
        if len(files) != 1 or not (models / files[0]["name"]).is_file():
            continue
        stated = facts(header(models / files[0]["name"]))
        if "max_context" in stated:
            offer["max_context"] = min(offer.get("max_context", stated["max_context"]), stated["max_context"])
        resources = offer.setdefault("resources", {})
        if "kv_bytes_per_token" in stated and "kv_bytes_per_token" not in resources:
            resources["kv_bytes_per_token"] = stated["kv_bytes_per_token"]
        if not resources:
            del offer["resources"]
    return document


def main(argv: list[str]) -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--models", type=Path, required=True, help="a folder holding the offers' model files")
    ap.add_argument("--check", action="store_true", help="fail when the file would change")
    ap.add_argument("path", type=Path, nargs="?", default=MODELS)
    args = ap.parse_args(argv)
    before = args.path.read_text(encoding="utf-8")
    after = json.dumps(fill(json.loads(before), args.models), indent=2, ensure_ascii=False) + "\n"
    if after == before:
        return 0
    if args.check:
        print("%s: the model files state other facts; run gguf_facts.py --models %s" % (args.path, args.models), file=sys.stderr)
        return 1
    args.path.write_text(after, encoding="utf-8", newline="\n")
    print("wrote %s; run the pack script and repin package_files" % args.path)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

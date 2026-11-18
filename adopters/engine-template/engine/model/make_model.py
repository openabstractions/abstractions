"""Writes a model file the template's engine reads: a .safetensors file
with no tensors, whose header metadata holds one line under "text".

  py -3.12 make_model.py "Hello from a downloaded model." verse.safetensors

It prints the file's size and SHA-256, the two values models.json gives.
"""
import hashlib
import json
import struct
import sys
from pathlib import Path


def main() -> int:
    if len(sys.argv) != 3:
        print(__doc__, file=sys.stderr)
        return 2
    text, out = sys.argv[1], Path(sys.argv[2])
    header = json.dumps({"__metadata__": {"text": text}}, separators=(",", ":")).encode()
    # The header's length is a multiple of 8, padded with spaces.
    header += b" " * (-len(header) % 8)
    data = struct.pack("<Q", len(header)) + header
    out.write_bytes(data)
    print(f"{out}: size {len(data)}, sha256 {hashlib.sha256(data).hexdigest()}")
    return 0


if __name__ == "__main__":
    sys.exit(main())

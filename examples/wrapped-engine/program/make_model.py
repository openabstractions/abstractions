"""Writes the Wordprint model file and prints its size, SHA-256 and checksum line.

  py -3.12 make_model.py wordprint-en.wpm
"""
import hashlib
import sys
from pathlib import Path

BODY = """wordprint-model 1
name wordprint-en
version 1.0.0
dimensions 384
word 1.0
gram 3 0.25
gram 4 0.3
gram 5 0.2
common 0.05 a an and are as at be but by for from has have i in is it its of on or that the this to was were will with you
"""


def checksum(data: bytes) -> str:
    """FNV-1a, 64 bit, with one mixing step, as wordprint.cpp computes it."""
    top = (1 << 64) - 1
    h = 14695981039346656037
    for byte in data:
        h = ((h ^ byte) * 1099511628211) & top
    h ^= h >> 32
    h = (h * 0xD6E8FEB86659FD93) & top
    return "%016x" % (h ^ (h >> 32))


def model(body: str = BODY) -> bytes:
    return body.encode() + b"checksum " + checksum(body.encode()).encode() + b"\n"


if __name__ == "__main__":
    if len(sys.argv) != 2:
        sys.exit(__doc__)
    Path(sys.argv[1]).write_bytes(model())
    print(f"{sys.argv[1]}: size {len(model())}, sha256 {hashlib.sha256(model()).hexdigest()}")

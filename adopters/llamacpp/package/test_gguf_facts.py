"""gguf_facts.py fills an offer's max_context and kv_bytes_per_token from its
GGUF header and keeps what the author wrote where the rule says so."""
from __future__ import annotations

import struct
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import gguf_facts  # noqa: E402


def gguf(path: Path, keys: dict) -> None:
    def s(text):
        raw = text.encode()
        return struct.pack("<Q", len(raw)) + raw
    body = b""
    for key, value in keys.items():
        body += s(key) + (struct.pack("<I", 8) + s(value) if isinstance(value, str) else struct.pack("<II", 4, value))
    path.write_bytes(b"GGUF" + struct.pack("<IQQ", 3, 0, len(keys)) + body)


def offer(name, **extra):
    return dict({"model": name, "files": [{"name": name + ".gguf"}]}, **extra)


class FillFromHeader(unittest.TestCase):
    def test_header_and_author(self):
        with tempfile.TemporaryDirectory() as scratch:
            models = Path(scratch)
            keys = {"general.architecture": "qwen", "qwen.context_length": 1048576, "qwen.block_count": 40,
                    "qwen.attention.head_count": 16, "qwen.attention.head_count_kv": 2, "qwen.attention.key_length": 256,
                    "qwen.attention.value_length": 256, "qwen.full_attention_interval": 4}
            for name in ("plain", "capped", "measured"):
                gguf(models / (name + ".gguf"), keys)
            document = {"offers": [offer("plain"), offer("capped", max_context=262144),
                                   offer("measured", resources={"kv_bytes_per_token": 23936}), offer("absent", max_context=9)]}
            out = gguf_facts.fill(document, models)["offers"]
            self.assertEqual(out[0]["max_context"], 1048576)
            self.assertEqual(out[0]["resources"]["kv_bytes_per_token"], 10 * 2 * 2 * 512)
            self.assertEqual(out[1]["max_context"], 262144)
            self.assertEqual(out[2]["resources"]["kv_bytes_per_token"], 23936)
            self.assertEqual(out[3], offer("absent", max_context=9))


if __name__ == "__main__":
    unittest.main()

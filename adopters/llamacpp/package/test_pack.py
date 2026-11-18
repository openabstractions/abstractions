"""package/pack.py refuses a --manifest that differs from the manifest the
provider embeds, before it builds anything, and seals only with the signing
receipt."""
from __future__ import annotations

import hashlib
import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
PACK = HERE / "pack.py"
MANIFEST = HERE.parent / "manifest" / "oa-engine.json"
sys.path.insert(0, str(Path(__file__).resolve().parent))
from pathlib import Path as _Path  # noqa: E402
for _root in _Path(__file__).resolve().parents:  # the repository's identity package; else an installed one
    if (_root / "openabstractions-flat/abstraction-identity/py").is_dir():
        sys.path.insert(1, str(_root / "openabstractions-flat/abstraction-identity/py"))
        break
from abstraction.identity.testisolation.personfolders import setUpModule, tearDownModule  # noqa: E402,F401 (per-user folders in a stand-in)


class PackRefusesAnotherManifest(unittest.TestCase):
    def test_refused(self) -> None:
        for pack, manifest in ((PACK, MANIFEST),):
            with tempfile.TemporaryDirectory() as scratch:
                changed = Path(scratch) / "oa-engine.json"
                changed.write_bytes(manifest.read_bytes().replace(b'"sha256"', b'"sha256" ', 1))
                bundle = Path(scratch) / "bundle.zip"
                bundle.write_bytes(b"")
                out = Path(scratch) / "package"
                result = subprocess.run([sys.executable, "-I", str(pack), "--bundle", str(bundle), "--manifest", str(changed), str(out)],
                                        capture_output=True, text=True)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("differs from", result.stderr)
                self.assertIn(str(changed), result.stderr)
                self.assertFalse(out.exists())


class SealProvesTheSignedProgram(unittest.TestCase):
    """The package seals only with the signing receipt; the shared tool takes it when given."""

    def make_root(self, scratch: Path) -> tuple[Path, Path]:
        root = scratch / "llamacpp"
        root.mkdir()
        (root / "declaration.json").write_text(json.dumps({"program": "llamacpp-provider.exe"}), encoding="utf-8")
        (root / "llamacpp-provider.exe").write_bytes(b"unsigned")
        sums = "".join("%s  %s\n" % (hashlib.sha256((root / n).read_bytes()).hexdigest(), n)
                       for n in ("declaration.json", "llamacpp-provider.exe"))
        (root / "SHA256SUMS").write_text(sums, encoding="utf-8", newline="\n")
        signed = scratch / "signed" / "llamacpp-provider.exe"
        signed.parent.mkdir()
        signed.write_bytes(b"signed")
        return root, signed

    def seal(self, pack: Path, *args: str) -> subprocess.CompletedProcess:
        return subprocess.run([sys.executable, "-I", str(pack), "seal", *args], capture_output=True, text=True)

    def test_receipt(self) -> None:
        caller = PACK
        shared = Path(__import__("pack").SHARED)
        with tempfile.TemporaryDirectory() as temp:
            scratch = Path(temp)
            root, signed = self.make_root(scratch)
            result = self.seal(caller, "--signed", str(signed), str(root))
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("--receipt", result.stderr)
            receipt = scratch / "signatures.json"
            row = {"member": "llamacpp/llamacpp-provider.exe", "unsigned_sha256": hashlib.sha256(b"other").hexdigest(),
                   "sha256": hashlib.sha256(b"signed").hexdigest()}
            receipt.write_text(json.dumps([row]), encoding="utf-8")
            result = self.seal(caller, "--signed", str(signed), "--receipt", str(receipt), str(root))
            self.assertIn("made from another program", result.stderr)
            row["unsigned_sha256"] = hashlib.sha256(b"unsigned").hexdigest()
            receipt.write_text(json.dumps([row]), encoding="utf-8")
            result = self.seal(caller, "--signed", str(signed), "--receipt", str(receipt), str(root))
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual((root / "llamacpp-provider.exe").read_bytes(), b"signed")
        with tempfile.TemporaryDirectory() as temp:
            root, signed = self.make_root(Path(temp))
            result = self.seal(shared, "--signed", str(signed), str(root))
            self.assertEqual(result.returncode, 0, result.stderr)


if __name__ == "__main__":
    unittest.main()

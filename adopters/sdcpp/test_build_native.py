"""Checks the sd-server recipe without a compiler or the upstream source.

py -3.12 -I adopters/sdcpp/test_build_native.py
"""

import json
import os
import re
import runpy
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest import mock
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
sys.path.insert(1, str(Path(__file__).resolve().parents[2] / "scripts"))
import build_native  # noqa: E402
from pathlib import Path as _Path  # noqa: E402
for _root in _Path(__file__).resolve().parents:  # the repository's identity package; else an installed one
    if (_root / "openabstractions-flat/abstraction-identity/py").is_dir():
        sys.path.insert(1, str(_root / "openabstractions-flat/abstraction-identity/py"))
        break
from abstraction.identity.testisolation.personfolders import setUpModule, tearDownModule  # noqa: E402,F401 (per-user folders in a stand-in)

GIT = shutil.which("git")


def git_env():
    return {"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull, "PATH": os.environ["PATH"],
            "SystemRoot": os.environ.get("SystemRoot", ""), "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t",
            "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"}


def run(repo, *args, **kwargs):
    return subprocess.run([GIT, "-C", str(repo), *args], env=git_env(), check=True, capture_output=True, **kwargs)


class Recipe(unittest.TestCase):
    def test_inputs_pin_each_patch_of_the_series(self):
        pin = build_native.inputs()
        files = set()
        for entry in pin["oa_delta"]["series"]:
            patch = build_native.UPSTREAM / entry["file"]
            self.assertEqual(build_native.measured(patch)[1], entry["sha256"], entry["file"])
            text = patch.read_text(encoding="utf-8")
            self.assertTrue(text.startswith("From 0000000000000000000000000000000000000000 "), entry["file"])
            self.assertIn("\nSubject: [PATCH ", text)
            self.assertNotIn("GIT binary patch", text)
            self.assertNotIn("\r\n", text)
            files |= set(re.findall(r"^diff --git a/(\S+) b/\1$", text, re.M))
        self.assertEqual(len(files), pin["oa_delta"]["files_changed"])
        self.assertEqual(sorted(p.name for p in build_native.UPSTREAM.glob("*.patch")),
                         [e["file"] for e in pin["oa_delta"]["series"]])
        self.assertEqual(pin["build"]["bundle"], "sd-master-462d675-oa.2-win-vulkan-x64.zip")
        self.assertIn("sd-server.exe", pin["build"]["outputs"])
        self.assertIn("sd-oa-engine.exe", pin["build"]["outputs"])
        self.assertIn("-DSD_SERVER_BUILD_FRONTEND=OFF", pin["build"]["cmake"])

    def test_a_patch_out_of_order_or_unpinned_is_refused(self):
        source = json.loads(build_native.SOURCE.read_text(encoding="utf-8"))
        for change in (lambda s: s["patches"].reverse(), lambda s: s["patches"][0].update(sha256="0" * 63),
                       lambda s: s["patches"][0].update(file="httplib.patch")):
            broken = json.loads(json.dumps(source))
            change(broken)
            with tempfile.TemporaryDirectory() as root:
                path = Path(root) / "SOURCE.json"
                path.write_text(json.dumps(broken), encoding="utf-8")
                with self.assertRaises(build_native.Refused):
                    build_native.source_pins(path)

    def test_the_windows_build_wraps_the_patched_tree_with_the_engine_project(self):
        pin = build_native.inputs()
        here = Path(__file__).resolve().parent
        staged = {e["source"]: e["dest"] for e in pin["oa_inputs"]}
        for name in ("CMakeLists.txt", "engine.cpp", "media.hpp", "parts.hpp"):
            self.assertEqual(staged["adopters/sdcpp/engine/" + name], "oa-engine/" + name)
            self.assertTrue((here / "engine" / name).is_file())
        work = Path("C:/w")
        script = build_native.build_script(work, pin, Path("C:/vcvars64.bat"), Path("C:/cmake.exe"),
                                           Path("C:/sdk") / pin["build"]["vulkan_sdk"])
        self.assertIn('-S "%s"' % (work / "oa-engine"), script)
        self.assertIn('"-DSD_SOURCE=C:/w/src"', script)
        self.assertIn('"-DSD_OA_INCLUDE=C:/w/oa-include"', script)
        self.assertIn(" sd-oa-engine ", script)

    def test_native_posix_build_keeps_the_oa_server_and_disables_foreign_media(self):
        for target, backend in (("linux-x64", "-DSD_VULKAN=ON"), ("macos-arm64", "-DSD_METAL=ON")):
            with self.subTest(target=target), mock.patch.object(build_native.posix_native, "build") as build:
                work = Path(__file__).resolve().parent
                self.assertEqual(build_native.main(["build", "--platform", target, "--work", str(work),
                                                     "--cmake", str(work / "cmake")]), 0)
                args, _, flags, engine = build.call_args.args
                self.assertEqual(args.platform, target)
                self.assertEqual(engine, "sd-server")
                self.assertIn(backend, flags)
                self.assertIn("-DSD_OA_INCLUDE=" + (work / "oa-include").as_posix(), flags)
                self.assertIn("-DSD_SERVER_BUILD_FRONTEND=OFF", flags)
                self.assertIn("-DSD_BUILD_SHARED_GGML_LIB=OFF", flags)
                self.assertIn("-DSD_WEBM=OFF", flags)
                self.assertIn("-DSD_WEBP=OFF", flags)
                self.assertIs(build.call_args.kwargs["verify_source"], build_native.verify_native_tree)

    def test_native_build_reproves_submodule_files_and_virtual_link_targets(self):
        with tempfile.TemporaryDirectory() as root:
            source = Path(root)
            (source / "CMakeLists.txt").write_text("source", encoding="utf-8")
            ggml = source / "ggml"
            ggml.mkdir()
            file = ggml / "src.cpp"
            file.write_text("pinned", encoding="utf-8")
            links = {".": {}, "ggml": {"SYSTEM.md": "OWN.md"}}
            sub = {"path": "ggml", "commit": "a" * 40, "links_left_out": ["SYSTEM.md"],
                   "tree": build_native.git_tree(ggml, set(), links=links["ggml"])}
            omitted = {"path": "frontend", "commit": "b" * 40}
            top = build_native.git_tree(source, set(), gitlinks={s["path"]: s["commit"] for s in (sub, omitted)})
            pin = {"upstream": {"submodules": [sub], "left_out": [omitted]}, "oa_delta": {"expected_tree": top}}
            receipt = {"source_links": links}
            build_native.verify_native_tree(source, pin, receipt)
            file.write_text("changed after materialization", encoding="utf-8")
            with self.assertRaisesRegex(build_native.Refused, "current submodule differs"):
                build_native.verify_native_tree(source, pin, receipt)
            file.write_text("pinned", encoding="utf-8")
            links["ggml"]["SYSTEM.md"] = "other.md"
            with self.assertRaisesRegex(build_native.Refused, "current submodule differs"):
                build_native.verify_native_tree(source, pin, receipt)
            links["ggml"]["SYSTEM.md"] = "OWN.md"
            (source / "frontend").mkdir()
            with self.assertRaisesRegex(build_native.Refused, "omitted submodule is present"):
                build_native.verify_native_tree(source, pin, receipt)

    def test_standalone_windows_recipe_has_no_shared_posix_import_requirement(self):
        with tempfile.TemporaryDirectory() as root:
            suite, work = Path(root) / "sdcpp", Path(root) / "work"
            suite.mkdir()
            work.mkdir()
            for name in ("build_native.py", "native-inputs.json"):
                shutil.copyfile(Path(__file__).resolve().parent / name, suite / name)
            shutil.copytree(Path(__file__).resolve().parent / "upstream", suite / "upstream")
            standalone = runpy.run_path(str(suite / "build_native.py"))
            pin = standalone["inputs"]()
            vcvars, cmake, sdk = suite / "vcvars64.bat", suite / "cmake.exe", suite / pin["build"]["vulkan_sdk"]
            self.assertIsNone(standalone["posix_native"])
            with mock.patch.object(standalone["subprocess"], "run") as run:
                self.assertEqual(standalone["main"](["build", "--work", str(work), "--vcvars", str(vcvars),
                                                     "--cmake", str(cmake), "--vulkan-sdk", str(sdk)]), 0)
                run.assert_called_once_with(["cmd.exe", "/d", "/c", str(work / "build-native.bat")], check=True)
            self.assertEqual((work / "build-native.bat").read_bytes(), build_native.build_script(work, pin, vcvars, cmake, sdk).encode())

    def test_git_tree_with_gitlinks_and_links_is_gits(self):
        with tempfile.TemporaryDirectory() as root:
            repo = Path(root) / "repo"
            repo.mkdir()
            run(repo, "init", "-q")
            (repo / "d").mkdir()
            (repo / "d" / "f.txt").write_bytes(b"hello\n")
            sub = "0123456789abcdef0123456789abcdef01234567"
            blob = run(repo, "hash-object", "-w", "--stdin", input=b"f.txt").stdout.decode().strip()
            run(repo, "update-index", "--add", "d/f.txt")
            run(repo, "update-index", "--add", "--cacheinfo", "160000,%s,d/sub" % sub)
            run(repo, "update-index", "--add", "--cacheinfo", "120000,%s,d/link" % blob)
            # The repository's own .git folder lies beside d; d's tree is compared.
            want = run(repo, "write-tree", "--prefix=d/").stdout.decode().strip()
            got = build_native.git_tree(repo / "d", set(), {"sub": sub}, {"link": "f.txt"})
            self.assertEqual(got, want)


@unittest.skipUnless(GIT, "git")
class Export(unittest.TestCase):
    """materialize's export: raw blobs from a checked bare repository."""

    def setUp(self):
        self.root = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.root, ignore_errors=True)
        work = self.root / "work"
        work.mkdir()
        run(work, "init", "-q")
        # An in-tree attribute that git archive would apply: the export
        # writes the blob as stored.
        (work / ".gitattributes").write_bytes(b"*.txt text eol=crlf\n*.sub export-subst\n")
        (work / "a.txt").write_bytes(b"one\ntwo\n")
        (work / "v.sub").write_bytes(b"$Format:%H$\n")
        (work / "tool.sh").write_bytes(b"#!/bin/sh\n")
        run(work, "add", ".")
        run(work, "update-index", "--chmod=+x", "tool.sh")
        run(work, "commit", "-q", "-m", "c")
        self.commit = run(work, "rev-parse", "HEAD").stdout.decode().strip()
        self.tree = run(work, "rev-parse", "HEAD^{tree}").stdout.decode().strip()
        self.bare = self.root / "bare.git"
        subprocess.run([GIT, "init", "-q", "--bare", str(self.bare)], env=git_env(), check=True)
        run(self.bare, "fetch", "-q", str(work), "HEAD")

    def export(self):
        dest = self.root / "out"
        if dest.exists():
            shutil.rmtree(dest)
        dest.mkdir()
        return dest, build_native.export(Path(GIT), self.bare, self.commit, dest, self.root)

    def test_blobs_are_written_raw_and_prove_the_tree(self):
        dest, (executable, links) = self.export()
        self.assertEqual((dest / "a.txt").read_bytes(), b"one\ntwo\n")
        self.assertEqual((dest / "v.sub").read_bytes(), b"$Format:%H$\n")
        self.assertEqual(executable, {"tool.sh"})
        self.assertEqual(build_native.git_tree(dest, executable, None, links), self.tree)

    def test_a_repository_that_could_run_or_rewrite_is_refused(self):
        config = (self.bare / "config").read_text(encoding="utf-8")
        for extra in ('[filter "x"]\n\tsmudge = evil\n', "[include]\n\tpath = elsewhere\n",
                      '[includeIf "gitdir:x"]\n\tpath = elsewhere\n', "[core]\n\thooksPath = h\n",
                      "[core]\n\tfsmonitor = evil\n", '[remote "o"]\n\turl = x\n'):
            (self.bare / "config").write_text(config + extra, encoding="utf-8")
            with self.assertRaises(build_native.Refused, msg=extra):
                self.export()
        (self.bare / "config").write_text(config, encoding="utf-8")
        (self.bare / "info").mkdir(exist_ok=True)
        (self.bare / "info" / "attributes").write_text("* filter=x\n", encoding="utf-8")
        with self.assertRaises(build_native.Refused):
            self.export()
        (self.bare / "info" / "attributes").unlink()
        self.export()


if __name__ == "__main__":
    unittest.main()

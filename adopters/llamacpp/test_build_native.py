"""Inert checks of the llama.cpp recipe: they launch no compiler and fetch
nothing. Run: py -3.12 -I adopters/llamacpp/test_build_native.py

OA_LLAMACPP_ARCHIVE, when set to the pinned source archive, adds the full
materialize run (extract, prove both trees, apply the patch); OA_LLAMACPP_GIT
names git for it.
"""

import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest
from unittest import mock
import zipfile

sys.path.insert(0, str(Path(__file__).resolve().parent))
from pathlib import Path as _Path  # noqa: E402
for _root in _Path(__file__).resolve().parents:  # the repository's identity package; else an installed one
    if (_root / "openabstractions-flat/abstraction-identity/py").is_dir():
        sys.path.insert(1, str(_root / "openabstractions-flat/abstraction-identity/py"))
        break
from abstraction.identity.testisolation.personfolders import setUpModule, tearDownModule  # noqa: E402,F401 (per-user folders in a stand-in)


HERE = Path(__file__).resolve().parent
SPEC = importlib.util.spec_from_file_location("llamacpp_build_native", HERE / "build_native.py")
B = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(B)
CHECKOUT = B.CHECKOUT
# The native build stages OpenAbstractions headers from the source tree or
# the repository's .installer/core; without them the tests that read them skip.
IN_SOURCE = all((CHECKOUT / e["source"]).is_file() for e in B.inputs()["oa_inputs"])


def tar_bytes(entries):
    """A gzip tar of (name, kind, data, mode) entries; kind is file, dir,
    symlink or fifo."""
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w:gz") as tar:
        for name, kind, data, mode in entries:
            info = tarfile.TarInfo(name)
            info.mode = mode
            if kind == "file":
                info.size = len(data)
                tar.addfile(info, io.BytesIO(data))
            elif kind == "dir":
                info.type = tarfile.DIRTYPE
                tar.addfile(info)
            elif kind == "symlink":
                info.type, info.linkname = tarfile.SYMTYPE, data.decode()
                tar.addfile(info)
            else:
                info.type = tarfile.FIFOTYPE
                tar.addfile(info)
    return buf.getvalue()


class Recipe(unittest.TestCase):
    def setUp(self):
        self.pin = B.inputs()
        self.tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.tmp, True)

    def test_the_recipe_pins_the_release_oa_ships(self):
        up = self.pin["upstream"]
        self.assertEqual(up["commit"], "88405c1afe4557e6e90e078650d94d61a3a568aa")
        self.assertEqual(up["source_archive"]["url"], "https://github.com/ggml-org/llama.cpp/archive/refs/tags/b13171.tar.gz")

    def test_each_patch_is_pinned_and_the_series_touches_only_its_files(self):
        files = set()
        for entry in self.pin["oa_delta"]["series"]:
            patch = B.UPSTREAM / entry["file"]
            self.assertEqual(B.measured(patch)[1], entry["sha256"], entry["file"])
            text = patch.read_text(encoding="utf-8")
            self.assertTrue(text.startswith("From 0000000000000000000000000000000000000000 "), entry["file"])
            self.assertIn("\nSubject: [PATCH ", text)
            self.assertNotIn("GIT binary patch", text)
            self.assertNotIn("\r\n", text)
            files |= set(re.findall(r"^diff --git a/(\S+) b/\1$", text, re.M))
        self.assertEqual(len(files), self.pin["oa_delta"]["files_changed"])
        self.assertTrue(all(f.startswith("src/") or f in ("common/arg.cpp", "common/common.cpp", "common/common.h", "tools/server/server-context.cpp", "include/llama.h", "ggml/include/ggml-backend.h", "ggml/src/ggml-backend.cpp", "ggml/src/ggml-vulkan/ggml-vulkan.cpp", "ggml/src/ggml-vulkan/ggml-vulkan-types.h", "vendor/cpp-httplib/httplib.cpp", "vendor/cpp-httplib/httplib.h") for f in files), files)
        self.assertEqual(sorted(p.name for p in B.UPSTREAM.glob("*.patch")), [e["file"] for e in self.pin["oa_delta"]["series"]])

    def test_a_patch_out_of_order_or_unpinned_is_refused(self):
        source = json.loads(B.SOURCE.read_text(encoding="utf-8"))
        for change in (lambda s: s["patches"].reverse(), lambda s: s["patches"][0].update(sha256="0" * 63),
                       lambda s: s["patches"][0].update(file="table-read-ahead.patch")):
            broken = json.loads(json.dumps(source))
            change(broken)
            path = self.tmp / "SOURCE.json"
            path.write_text(json.dumps(broken), encoding="utf-8")
            with self.assertRaises(B.Refused):
                B.source_pins(path)

    @unittest.skipUnless(IN_SOURCE, "the OpenAbstractions source tree holds the staged headers")
    def test_the_oa_inputs_are_this_checkouts_generated_receiver_and_primitives(self):
        for entry in self.pin["oa_inputs"]:
            source = CHECKOUT / entry["source"]
            self.assertTrue(source.is_file(), entry["source"])
        receiver = (CHECKOUT / self.pin["oa_inputs"][0]["source"]).read_text(encoding="utf-8")
        self.assertTrue(receiver.startswith("// Code generated by abstraction-idl from abstraction-storage/lend2.thrift. DO NOT EDIT."))

    def test_the_build_fetches_nothing(self):
        flags = set(self.pin["build"]["cmake"])
        for off in ("LLAMA_OPENSSL", "LLAMA_BUILD_BORINGSSL", "LLAMA_BUILD_UI", "LLAMA_USE_PREBUILT_UI", "GGML_OPENMP", "LLAMA_LLGUIDANCE"):
            self.assertIn("-D%s=OFF" % off, flags)
        self.assertIn("-DGGML_VULKAN=ON", flags)
        self.assertIn("-DGGML_BACKEND_DL=ON", flags)

    def test_a_cmake_flag_is_one_plain_name_and_value(self):
        for bad in ('-DX=a b', '-DX="a"', "-DX=a&calc", "--trace"):
            pin = json.loads(B.INPUTS.read_text(encoding="utf-8"))
            pin["build"]["cmake"] = [bad]
            path = self.tmp / "inputs.json"
            path.write_text(json.dumps(pin), encoding="utf-8")
            with self.assertRaises(B.Refused, msg=bad):
                B.inputs(path)

    def test_extract_refuses_what_a_source_archive_may_not_hold(self):
        cases = {
            "link": [("top", "dir", b"", 0o755), ("top/a", "symlink", b"/etc/passwd", 0o777)],
            "fifo": [("top/a", "fifo", b"", 0o644)],
            "escape": [("top/../x", "file", b"x", 0o644)],
            "absolute": [("/top/x", "file", b"x", 0o644)],
            "outside top": [("other/x", "file", b"x", 0o644)],
            "git": [("top/.git/config", "file", b"x", 0o644)],
            "drive": [("top/C:x", "file", b"x", 0o644)],
        }
        for name, entries in cases.items():
            archive = self.tmp / (name.replace(" ", "-") + ".tar.gz")
            archive.write_bytes(tar_bytes(entries))
            dest = self.tmp / ("out-" + name.replace(" ", "-"))
            with self.assertRaises(B.Refused, msg=name):
                B.extract(archive, dest, "top")
            self.assertFalse(dest.exists(), name)

    def test_extract_writes_files_with_their_executable_bit_into_a_new_folder(self):
        archive = self.tmp / "ok.tar.gz"
        archive.write_bytes(tar_bytes([("top", "dir", b"", 0o755), ("top/a.txt", "file", b"a\n", 0o644),
                                       ("top/sub/run.sh", "file", b"#!/bin/sh\n", 0o755)]))
        root = B.extract(archive, self.tmp / "out", "top")
        self.assertEqual((root / "a.txt").read_bytes(), b"a\n")
        self.assertEqual(B.executable_paths(archive, "top"), {"sub/run.sh"})
        with self.assertRaises(B.Refused):
            B.extract(archive, self.tmp / "out", "top")

    @unittest.skipUnless(shutil.which("git"), "git is not on PATH")
    def test_the_tree_id_is_gits(self):
        root = self.tmp / "tree"
        (root / "sub" / "deep").mkdir(parents=True)
        (root / "b.txt").write_bytes(b"b\n")
        (root / "a-b").write_bytes(b"dash sorts before the folder\n")
        (root / "a").mkdir()
        (root / "a" / "x").write_bytes(b"x")
        (root / "sub" / "deep" / "run.sh").write_bytes(b"#!/bin/sh\n")
        env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
        git = lambda *a: subprocess.run(["git", "-C", str(root), "-c", "core.autocrlf=false", *a], env=env, check=True, capture_output=True, text=True).stdout.strip()
        git("init", "-q")
        git("add", "-A")
        git("update-index", "--chmod=+x", "sub/deep/run.sh")
        want = git("write-tree")
        shutil.rmtree(root / ".git", onerror=lambda f, p, e: (os.chmod(p, 0o700), f(p)))
        self.assertEqual(B.git_tree(root, {"sub/deep/run.sh"}), want)

    def test_the_build_script_runs_the_pinned_recipe_by_absolute_paths(self):
        work = self.tmp / "work"
        vcvars = Path(r"C:\VS\VC\Auxiliary\Build\vcvars64.bat")
        cmake = Path(r"C:\VS\cmake.exe")
        sdk = Path(r"C:\VulkanSDK\1.4.357.0")
        script = B.build_script(work, self.pin, vcvars, cmake, sdk)
        for flag in self.pin["build"]["cmake"]:
            self.assertIn('"%s"' % flag, script)
        self.assertIn('"-DLLAMA_OA_INCLUDE=%s"' % (work / "oa-include").as_posix(), script)
        self.assertIn("--target " + " ".join(self.pin["build"]["targets"]), script)
        self.assertIn('call "%s"' % vcvars, script)
        with self.assertRaises(B.Refused):
            B.build_script(work, self.pin, Path("vcvars64.bat"), cmake, sdk)
        with self.assertRaises(B.Refused):
            B.build_script(work, self.pin, vcvars, cmake, Path(r"C:\VulkanSDK\1.3.0.0"))

    def posix_fixture(self, target):
        if not IN_SOURCE:
            self.skipTest("the OpenAbstractions source tree holds the staged headers")
        work = self.tmp / target / "build with spaces"
        (work / "src").mkdir(parents=True)
        (work / "src" / "CMakeLists.txt").touch()
        pin = dict(self.pin, oa_delta=dict(self.pin["oa_delta"], expected_tree=B.git_tree(work / "src", None)))
        receipt = dict(schema=1, phase="materialize", commit=pin["upstream"]["commit"],
                       tree=pin["upstream"]["tree"], patch=pin["oa_delta"])
        (work / "materialize-receipt.json").write_text(json.dumps(receipt), encoding="utf-8")
        for entry in pin["oa_inputs"]:
            dst = work / entry["dest"]
            dst.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(CHECKOUT / entry["source"], dst)
        args = ["build", "--platform", target, "--work", str(work)]
        for tool in ("cmake", "cc", "cxx", "ninja"):
            path = work / tool
            path.touch()
            args.extend(("--" + tool, str(path)))
        if target == "linux-x64":
            sdk = work / self.pin["build"]["vulkan_sdk"] / "x86_64"
            for relative in ("bin/glslc", "include/vulkan/vulkan.h", "lib/VulkanLoader/lib/libvulkan.so",
                             "share/cmake/SPIRV-Headers/SPIRV-HeadersConfig.cmake"):
                path = sdk / relative
                path.parent.mkdir(parents=True, exist_ok=True)
                path.touch()
            args.extend(("--vulkan-sdk", str(sdk)))
        else:
            sdk = work / "MacOSX.sdk"
            sdk.mkdir()
            args.extend(("--macos-sdk", str(sdk), "--macos-minimum", "12.0"))
        return args, work, sdk, pin

    def test_posix_entry_point_builds_exact_target_for_each_native_gpu(self):
        targets = (
            ("linux-x64", "Linux", "x86_64", "-DGGML_VULKAN=ON", "7f454c4602010000000000000000000003003e00"),
            ("macos-arm64", "Darwin", "arm64", "-DGGML_METAL_EMBED_LIBRARY=ON", "cffaedfe0c0000010000000002000000"),
        )
        for target, system, machine, gpu, header in targets:
            with self.subTest(target=target):
                args, work, sdk, pin = self.posix_fixture(target)

                def cmake(command, **kwargs):
                    if "--build" in command:
                        output = work / "build" / "bin" / "llama-server"
                        output.parent.mkdir(parents=True)
                        output.write_bytes(bytes.fromhex(header).ljust(32, b"\0"))

                recipe = B.posix_native
                with mock.patch.object(B, "inputs", return_value=pin), \
                        mock.patch.object(recipe.platform, "system", return_value=system), \
                        mock.patch.object(recipe.platform, "machine", return_value=machine), \
                        mock.patch.object(recipe.subprocess, "run", side_effect=cmake) as run:
                    self.assertEqual(B.main(args), 0)
                configure, build = run.call_args_list
                flags = configure.args[0]
                self.assertIn(gpu, flags)
                self.assertIn("-DLLAMA_BUILD_UI=OFF", flags)
                self.assertIn("-DBUILD_SHARED_LIBS=OFF", flags)
                self.assertIn("-DLLAMA_OA_INCLUDE=" + (work / "oa-include").as_posix(), flags)
                self.assertNotIn("-DGGML_CPU_ALL_VARIANTS=ON", flags)
                self.assertEqual(build.args[0][-2:], ["--target", "llama-server"])
                self.assertEqual(configure.kwargs["env"]["CC"], str(work / "cc"))
                if system == "Linux":
                    self.assertIn("-DVulkan_GLSLC_EXECUTABLE=" + str(sdk / "bin" / "glslc"), flags)
                else:
                    self.assertIn("-DCMAKE_OSX_SYSROOT=" + str(sdk), flags)
                    self.assertIn("-DCMAKE_OSX_ARCHITECTURES=arm64", flags)

    def test_posix_build_maps_the_work_path_out_of_compiled_file_names(self):
        for target, system, machine in (("linux-x64", "Linux", "x86_64"), ("macos-arm64", "Darwin", "arm64")):
            with self.subTest(target=target):
                args, work, _, pin = self.posix_fixture(target)
                recipe = B.posix_native
                with mock.patch.object(B, "inputs", return_value=pin), \
                        mock.patch.object(recipe.platform, "system", return_value=system), \
                        mock.patch.object(recipe.platform, "machine", return_value=machine), \
                        mock.patch.object(recipe.subprocess, "run", side_effect=OSError("stop after configure")) as run:
                    with self.assertRaises(OSError):
                        B.main(args)
                flags = run.call_args_list[0].args[0]
                for language in ("C", "CXX"):
                    prefix = "-DCMAKE_%s_FLAGS=" % language
                    value = [flag[len(prefix):] for flag in flags if flag.startswith(prefix)]
                    self.assertEqual(len(value), 1, language)
                    # The work path has spaces; the shell Ninja compiles through sees one argument.
                    self.assertEqual(shlex.split(value[0]), ["-ffile-prefix-map=%s=." % work.resolve()])

    def test_wrong_native_host_and_existing_build_refuse_before_cmake(self):
        args, work, _, pin = self.posix_fixture("macos-arm64")
        recipe = B.posix_native
        with mock.patch.object(B, "inputs", return_value=pin), \
                mock.patch.object(recipe.platform, "system", return_value="Darwin"), \
                mock.patch.object(recipe.platform, "machine", return_value="x86_64"), \
                mock.patch.object(recipe.subprocess, "run") as run:
            self.assertEqual(B.main(args), 3)
            run.assert_not_called()
        (work / "build").mkdir()
        with mock.patch.object(B, "inputs", return_value=pin), \
                mock.patch.object(recipe.platform, "system", return_value="Darwin"), \
                mock.patch.object(recipe.platform, "machine", return_value="arm64"), \
                mock.patch.object(recipe.subprocess, "run") as run:
            self.assertEqual(B.main(args), 3)
            run.assert_not_called()

    def test_native_build_refuses_a_receipt_from_another_recipe(self):
        args, work, _, pin = self.posix_fixture("linux-x64")
        receipt = work / "materialize-receipt.json"
        summary = json.loads(receipt.read_text(encoding="utf-8"))
        summary["commit"] = "0" * 40
        receipt.write_text(json.dumps(summary), encoding="utf-8")
        recipe = B.posix_native
        with mock.patch.object(B, "inputs", return_value=pin), \
                mock.patch.object(recipe.platform, "system", return_value="Linux"), \
                mock.patch.object(recipe.platform, "machine", return_value="x86_64"), \
                mock.patch.object(recipe.subprocess, "run") as run:
            self.assertEqual(B.main(args), 3)
            run.assert_not_called()

    def test_staged_source_or_header_changed_after_materialization_refuses_cmake(self):
        args, work, _, pin = self.posix_fixture("linux-x64")
        recipe = B.posix_native
        for changed in (work / "src" / "CMakeLists.txt", work / pin["oa_inputs"][0]["dest"]):
            with self.subTest(changed=changed.name):
                original = changed.read_bytes()
                changed.write_bytes(original + b"staged edit")
                with mock.patch.object(B, "inputs", return_value=pin), \
                        mock.patch.object(recipe.platform, "system", return_value="Linux"), \
                        mock.patch.object(recipe.platform, "machine", return_value="x86_64"), \
                        mock.patch.object(recipe.subprocess, "run") as run:
                    self.assertEqual(B.main(args), 3)
                    run.assert_not_called()
                changed.write_bytes(original)

    def test_the_bundle_is_deterministic_and_holds_exactly_the_outputs(self):
        receipts = []
        for run in ("one", "two"):
            work = self.tmp / run
            folder = work / "build" / "bin"
            folder.mkdir(parents=True)
            for name in self.pin["build"]["outputs"]:
                (folder / name).write_bytes(hashlib.sha256(name.encode()).digest())
            (folder / "llama-server.pdb").write_bytes(b"symbols stay out")
            (work / "src").mkdir()
            (work / "src" / "LICENSE").write_bytes(b"MIT licence text")
            receipts.append(B.bundle(work, B.BUILD_ZIP, self.pin))
        self.assertEqual(receipts[0]["bundle"], receipts[1]["bundle"])
        with zipfile.ZipFile(self.tmp / "one" / B.BUILD_ZIP) as zf:
            self.assertEqual(zf.namelist(), sorted(self.pin["build"]["outputs"] + ["llama.cpp.txt"]))
            self.assertEqual(zf.read("llama.cpp.txt"), b"MIT licence text")
            self.assertTrue(all(i.date_time == B.ZIP_TIME and i.compress_type == zipfile.ZIP_STORED for i in zf.infolist()))
        extra = self.tmp / "extra"
        (extra / "build" / "bin").mkdir(parents=True)
        for name in self.pin["build"]["outputs"] + ["llama-cli.exe"]:
            (extra / "build" / "bin" / name).write_bytes(b"x")
        with self.assertRaises(B.Refused):
            B.bundle(extra, B.BUILD_ZIP, self.pin)

    def test_repin_writes_the_build_receipt_into_the_chat_package(self):
        # The release build re-pins after signing: the package takes the
        # build ZIP's files, the installer bundle derived from it with the
        # pinned runtime, loans for its weights, and a slot_state profile.
        work = self.tmp / "work"
        (work / "build" / "bin").mkdir(parents=True)
        for name in self.pin["build"]["outputs"]:
            (work / "build" / "bin" / name).write_bytes(hashlib.sha256(name.encode()).digest())
        (work / "src").mkdir()
        (work / "src" / "LICENSE").write_bytes(b"MIT licence text")
        built = B.bundle(work, B.BUILD_ZIP, self.pin)
        runtime = self.tmp / "Microsoft.VC145.CRT"
        runtime.mkdir()
        manifest = json.loads(B.MANIFEST.read_text(encoding="utf-8"))
        pins = []
        for name in ("msvcp140.dll", "vcruntime140.dll", "vcruntime140_1.dll"):
            data = ("fixture runtime " + name).encode()
            (runtime / name).write_bytes(data)
            pins.append({"path": name, "size": len(data), "sha256": hashlib.sha256(data).hexdigest()})
        manifest["builds"][0]["runtime"]["files"] = pins
        target = self.tmp / "oa-engine.json"
        target.write_text(json.dumps(manifest), encoding="utf-8")
        identity = B.repin(work, runtime, target)
        written = json.loads(target.read_text(encoding="utf-8"))
        build = written["builds"][0]
        self.assertEqual(written["version"], B.PACKAGE_VERSION)
        self.assertEqual(build["archive"]["sha256"], built["bundle"]["sha256"])
        self.assertEqual([f["path"] for f in build["files"]], [f["path"] for f in built["files"]])
        self.assertEqual(build["bundle"]["sha256"], identity["bundle"]["sha256"])
        self.assertEqual(B.measured(work / "llama-b13171-oa.3-win-vulkan-x64.zip"), (build["bundle"]["size"], build["bundle"]["sha256"]))
        self.assertEqual(next(p for p in written["parts"] if p["role"] == "weights")["loans"], ["device:vk_nt", "mapping", "promise", "path"])
        self.assertEqual(next(p for p in written["parts"] if p["role"] == "projector")["loans"], ["path"])
        self.assertEqual(written["profile"]["slot_state"], "target+draft-inline")
        self.assertIs(written["profile"]["prefill_share"], True)
        self.assertNotIn("excluded", build)

    @unittest.skipUnless(os.environ.get("OA_LLAMACPP_ARCHIVE"), "OA_LLAMACPP_ARCHIVE names the pinned source archive")
    def test_materialize_proves_the_source_and_the_patched_tree(self):
        git = Path(os.environ.get("OA_LLAMACPP_GIT") or shutil.which("git"))
        receipt = B.materialize(Path(os.environ["OA_LLAMACPP_ARCHIVE"]), self.tmp / "work", git, CHECKOUT, self.pin)
        self.assertEqual(receipt["tree"], self.pin["upstream"]["tree"])
        self.assertTrue((self.tmp / "work" / "src" / "src" / "llama-oa-loan.cpp").is_file())
        self.assertTrue((self.tmp / "work" / "oa-include" / "oa_model_bytes.h").is_file())



class BuildInfo(unittest.TestCase):
    def test_version_names_the_release_and_oa_package_never_git(self):
        pin = B.inputs()
        flags = B.cmake_arguments(Path("work"), pin)
        self.assertIn("-DLLAMA_BUILD_NUMBER=" + pin["upstream"]["release"][1:], flags)
        self.assertIn("-DLLAMA_BUILD_COMMIT=" + B.PACKAGE_VERSION, flags)
        B.check_flags(B.build_info(pin))


if __name__ == "__main__":
    unittest.main()

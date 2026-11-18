"""pack.py installer: the MSI names the publisher oa-engine.json gives as
its maker, and shows a web address only for a publisher that has one."""
from __future__ import annotations

import contextlib
import hashlib
import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
import xml.etree.ElementTree as ET
from unittest import mock
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(Path(__file__).resolve().parent))
from pathlib import Path as _Path  # noqa: E402
for _root in _Path(__file__).resolve().parents:  # the repository's identity package; else an installed one
    if (_root / "openabstractions-flat/abstraction-identity/py").is_dir():
        sys.path.insert(1, str(_root / "openabstractions-flat/abstraction-identity/py"))
        break
from abstraction.identity.testisolation.personfolders import setUpModule, tearDownModule  # noqa: E402,F401 (per-user folders in a stand-in)
WIX = "{http://wixtoolset.org/schemas/v4/wxs}"


def pack_module() -> dict:
    namespace: dict = {"__name__": "pack", "__file__": str(HERE / "pack.py")}
    exec(compile((HERE / "pack.py").read_text(encoding="utf-8"), str(HERE / "pack.py"), "exec"), namespace)
    # The tests never read the installed OpenAbstractions.
    namespace["installed_tools"] = lambda: []
    return namespace


VCVARS = os.environ.get("OA_ENDPOINT_VCVARS", "")
# The OpenAbstractions source's installer folder, which builds the package steps.
CORE_INSTALLER = Path(os.environ.get("OA_CORE_INSTALLER", "") or HERE / "no-core-installer")
CORE_ACTIONS = CORE_INSTALLER / "package_actions.py"


def core_actions(folder: Path) -> Path:
    """package_actions.dll as the core's build makes it (installer/package_actions.py)."""
    import importlib.util
    spec = importlib.util.spec_from_file_location("core_package_actions", CORE_ACTIONS)
    owner = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(owner)
    return owner.build(folder, "0.9.1", Path(VCVARS))


def execute_sequence(msi: Path) -> dict:
    """{action: sequence} of the MSI's InstallExecuteSequence table, as Windows Installer reads it."""
    import warnings
    with warnings.catch_warnings():
        warnings.simplefilter("ignore", DeprecationWarning)
        import msilib
    view = msilib.OpenDatabase(str(msi), msilib.MSIDBOPEN_READONLY).OpenView("SELECT Action, Sequence FROM InstallExecuteSequence")
    view.Execute(None)
    rows = {}
    while (record := view.Fetch()) is not None:
        rows[record.GetString(1)] = record.GetInteger(2)
    view.Close()
    return rows


def stage_root(folder: Path, publisher: str) -> Path:
    root = folder / "echo-poet"
    root.mkdir()
    (root / "echo-poet-provider.exe").write_bytes(b"MZ provider")
    (root / "oa-engine.json").write_text(json.dumps({"name": "echo-poet", "version": "1.0.0", "title": "OpenAbstractions for Echo Poet",
                                                     "publisher": publisher}), encoding="utf-8")
    (root / "declaration.json").write_text(json.dumps({"program": "echo-poet-provider.exe"}), encoding="utf-8")
    sums = ["%s  %s" % (hashlib.sha256((root / n).read_bytes()).hexdigest(), n)
            for n in ("echo-poet-provider.exe", "oa-engine.json", "declaration.json")]
    (root / "SHA256SUMS").write_text("\n".join(sums) + "\n", encoding="utf-8")
    return root


@unittest.skipUnless(shutil.which("wix") and (CORE_INSTALLER / "apps").is_dir(), "needs WiX and OA_CORE_INSTALLER")
class InstallerMaker(unittest.TestCase):
    def test_maker_follows_the_publisher_and_the_address_its_author(self) -> None:
        """Any author's --about address is the support link; none gives no link."""
        pack = pack_module()
        for publisher, address in (("Echo Poet Ltd", None), ("Echo Poet Ltd", "https://echo-poet.example/support")):
            with self.subTest(address=address), tempfile.TemporaryDirectory() as scratch:
                root = stage_root(Path(scratch), publisher)
                out = Path(scratch) / "out"
                about_words = ["--about", address] if address else []
                self.assertEqual(pack["installer"]([str(root), str(out), "--version", "1.0.0", *about_words]), 0)
                msi = out / "OpenAbstractions-for-Echo-Poet-1.0.0.msi"
                decompiled = Path(scratch) / "decompiled.wxs"
                subprocess.run(["wix", "msi", "decompile", str(msi), "-o", str(decompiled)], check=True, capture_output=True)
                package = ET.parse(decompiled).getroot().find(WIX + "Package")
                self.assertEqual(package.get("Manufacturer"), publisher)
                about = [p.get("Value") for p in package.iter(WIX + "Property") if p.get("Id") == "ARPURLINFOABOUT"]
                self.assertEqual(about, [address] if address else [])


@unittest.skipUnless(shutil.which("wix") and (CORE_INSTALLER / "apps").is_dir(), "needs WiX and OA_CORE_INSTALLER")
class InstallerVersion(unittest.TestCase):
    def test_version_comes_from_the_manifest(self) -> None:
        with tempfile.TemporaryDirectory() as scratch:
            root = stage_root(Path(scratch), "Echo Poet Ltd")
            out = Path(scratch) / "out"
            self.assertEqual(pack_module()["installer"]([str(root), str(out)]), 0)
            self.assertTrue((out / "OpenAbstractions-for-Echo-Poet-1.0.0.msi").is_file())


@unittest.skipUnless(shutil.which("wix") and (CORE_INSTALLER / "apps").is_dir(), "needs WiX and OA_CORE_INSTALLER")
class InstallerPackageSteps(unittest.TestCase):
    def test_the_msi_moves_a_running_provider_aside_in_its_own_transaction(self) -> None:
        """pack.py installer builds the package steps and carries them: an
        update or removal moves the provider aside before the earlier package
        goes, a rollback puts it back, and Restart Manager closes nothing."""
        pack = pack_module()
        if pack["vcvars64"]() is None:
            self.skipTest("needs the Visual Studio C++ tools (x64)")
        with tempfile.TemporaryDirectory() as scratch:
            root = stage_root(Path(scratch), "Echo Poet Ltd")
            out = Path(scratch) / "out"
            self.assertEqual(pack["installer"]([str(root), str(out), "--version", "1.0.0"]), 0)
            decompiled = Path(scratch) / "decompiled.wxs"
            subprocess.run(["wix", "msi", "decompile", str(out / "OpenAbstractions-for-Echo-Poet-1.0.0.msi"), "-o", str(decompiled)],
                           check=True, capture_output=True)
            package = ET.parse(decompiled).getroot().find(WIX + "Package")
            actions = {a.get("Id"): a.attrib for a in package.iter(WIX + "CustomAction")}
            for scope, impersonate in (("Machine", "no"), ("Account", "yes")):
                for step, entry, kind in (("Move", "MovePackageAside", None), ("Restore", "RestorePackageAside", "rollback"),
                                          ("Delete", "DeletePackageAside", "commit")):
                    action = actions[step + scope + "Aside"]
                    self.assertEqual(action.get("DllEntry"), entry)
                    self.assertEqual(action.get("Execute"), kind or "deferred")
                    self.assertEqual(action.get("Impersonate", "yes"), impersonate)
                    # A provider that stays held fails the installation; the rollback keeps the old version.
                    self.assertEqual(action.get("Return", "check"), "check" if step == "Move" else "ignore")
            sequence = execute_sequence(out / "OpenAbstractions-for-Echo-Poet-1.0.0.msi")
            self.assertEqual([a for a in sorted(sequence, key=sequence.get)
                              if sequence["InstallInitialize"] <= sequence[a] <= sequence["InstallFiles"]][:10],
                             ["InstallInitialize", "RestoreMachineAside", "MoveMachineAside", "DeleteMachineAside",
                              "RestoreAccountAside", "MoveAccountAside", "DeleteAccountAside", "InstallExecute",
                              "RemoveExistingProducts", "ProcessComponents"])
            data = {a.get("Property"): a.get("Value") for a in package.iter(WIX + "CustomAction") if a.get("Property")}
            self.assertEqual(data["MoveMachineAside"], "machine|engines\\echo-poet\\echo-poet-provider.exe")
            self.assertEqual(data["MoveAccountAside"], "account|engines\\echo-poet\\echo-poet-provider.exe")
            properties = {p.get("Id"): p.get("Value") for p in package.iter(WIX + "Property")}
            self.assertEqual(properties.get("MSIRESTARTMANAGERCONTROL"), "DisableShutdown")
            self.assertEqual(properties.get("REBOOT"), "ReallySuppress")


@unittest.skipUnless(os.name == "nt" and Path(VCVARS).is_file() and CORE_ACTIONS.is_file(),
                     "needs OA_ENDPOINT_VCVARS and OA_CORE_INSTALLER")
class ActionsSource(unittest.TestCase):
    """pack.py installer takes package_actions.dll from --actions, the installed
    OpenAbstractions and a local Visual Studio build, in that order."""

    @classmethod
    def setUpClass(cls) -> None:
        cls.scratch = tempfile.TemporaryDirectory()
        cls.core = core_actions(Path(cls.scratch.name) / "tools")

    @classmethod
    def tearDownClass(cls) -> None:
        cls.scratch.cleanup()

    def find(self, given=None, tools=(), compiler=None) -> tuple[Path, str]:
        pack, said = pack_module(), io.StringIO()
        built = []
        pack["build_actions"] = lambda out, vcvars: built.append(vcvars) or self.core
        with contextlib.redirect_stdout(said):
            dll = pack["find_actions"](given, Path(self.scratch.name) / "out", tools=lambda: list(tools),
                                       compiler=lambda: compiler)
        return dll, said.getvalue().strip()

    def test_the_order_and_the_line_that_names_the_source(self) -> None:
        other = Path(self.scratch.name) / "elsewhere"
        other.mkdir(exist_ok=True)
        shutil.copyfile(self.core, other / "package_actions.dll")
        dll, said = self.find(given=other / "package_actions.dll", tools=[self.core.parent], compiler=Path("vcvars64.bat"))
        self.assertEqual((dll, said), (other / "package_actions.dll", "pack: package steps %s, given with --actions" % dll))
        dll, said = self.find(tools=[Path(self.scratch.name) / "absent", self.core.parent], compiler=Path("vcvars64.bat"))
        self.assertEqual((dll, said), (self.core, "pack: package steps %s, from the installed OpenAbstractions" % self.core))
        dll, said = self.find(compiler=Path("vcvars64.bat"))
        self.assertEqual(said, "pack: package steps %s, built here with the Visual Studio C++ tools" % self.core)

    def test_with_none_the_sentence_names_openabstractions_first(self) -> None:
        with self.assertRaises(SystemExit) as stop:
            self.find()
        words = str(stop.exception.code)
        self.assertLess(words.index("install OpenAbstractions 0.9.1 first"), words.index("Visual Studio C++ tools"))

    def test_a_dll_with_other_steps_stops(self) -> None:
        system = Path(os.environ["SystemRoot"]) / "System32" / "version.dll"
        with self.assertRaises(SystemExit) as stop:
            self.find(given=system)
        self.assertEqual(str(stop.exception.code),
                         "pack: %s has package steps version none, and this pack.py builds installers for version %d"
                         % (system, pack_module()["ACTIONS_VERSION"]))


@unittest.skipUnless(os.name == "nt" and shutil.which("wix") and Path(VCVARS).is_file() and CORE_ACTIONS.is_file(),
                     "needs WiX, OA_ENDPOINT_VCVARS and OA_CORE_INSTALLER")
class InstallerWithoutCompiler(unittest.TestCase):
    def test_the_example_builds_with_no_compiler_and_no_vswhere(self) -> None:
        """With no Visual Studio on PATH and no vswhere, pack.py installer
        takes the package steps from the installed OpenAbstractions' tools
        folder and writes the MSI."""
        with tempfile.TemporaryDirectory() as scratch:
            scratch = Path(scratch)
            tools = scratch / "OpenAbstractions" / "tools"
            core_actions(tools)
            empty = scratch / "no-programs"
            empty.mkdir()
            path = os.pathsep.join(p for p in os.environ.get("PATH", "").split(os.pathsep)
                                   if p and not (Path(p) / "cl.exe").is_file() and not (Path(p) / "vswhere.exe").is_file())
            saved = {k: os.environ.get(k) for k in ("PATH", "ProgramFiles", "ProgramFiles(x86)")}
            os.environ.update({"PATH": path, "ProgramFiles": str(empty), "ProgramFiles(x86)": str(empty)})
            try:
                pack = pack_module()
                pack["installed_tools"] = lambda: [tools]
                self.assertIsNone(pack["vcvars64"]())
                self.assertIsNone(shutil.which("cl"))
                root = stage_root(scratch, "Echo Poet Ltd")
                said = io.StringIO()
                with contextlib.redirect_stdout(said):
                    self.assertEqual(pack["installer"]([str(root), str(scratch / "out")]), 0)
            finally:
                for key, value in saved.items():
                    if value is None:
                        os.environ.pop(key, None)
                    else:
                        os.environ[key] = value
            self.assertIn("pack: package steps %s, from the installed OpenAbstractions" % (tools / "package_actions.dll"), said.getvalue())
            self.assertTrue((scratch / "out" / "OpenAbstractions-for-Echo-Poet-1.0.0.msi").is_file())


class PackageFiles(unittest.TestCase):
    def test_the_manifest_pins_the_declaration_and_the_offers(self) -> None:
        with tempfile.TemporaryDirectory() as scratch:
            package = Path(scratch)
            shutil.copytree(HERE / "manifest", package, dirs_exist_ok=True)
            pack = pack_module()
            pack["pin_package_files"](package)
            listed = json.loads((package / "oa-engine.json").read_text(encoding="utf-8"))["package_files"]
            self.assertEqual(listed, {name: hashlib.sha256((package / name).read_bytes()).hexdigest()
                                      for name in ("declaration.json", "models.json")})
            self.assertFalse(pack["pin_package_files"](package), "a second run changes nothing")
            (package / "models.json").write_text("{}", encoding="utf-8")
            self.assertTrue(pack["pin_package_files"](package))


class RootManifest(unittest.TestCase):
    def test_the_provider_embeds_the_manifest_its_root_carries(self) -> None:
        with tempfile.TemporaryDirectory() as scratch:
            manifest = Path(scratch) / "oa-engine.json"
            manifest.write_bytes(b"windows root")
            seen = []
            pack = pack_module()
            self.assertEqual(pack["built_with"](manifest, b"linux root", lambda: seen.append(manifest.read_bytes()) or 0), 0)
            self.assertEqual(seen, [b"linux root"])
            self.assertEqual(manifest.read_bytes(), b"windows root")
            with self.assertRaises(RuntimeError):
                pack["built_with"](manifest, b"linux root", lambda: (_ for _ in ()).throw(RuntimeError("build")))
            self.assertEqual(manifest.read_bytes(), b"windows root")

    def test_a_killed_build_leaves_the_manifest_restored_at_the_next_call(self) -> None:
        with tempfile.TemporaryDirectory() as scratch:
            manifest = Path(scratch) / "oa-engine.json"
            manifest.write_bytes(b"windows root")
            pack = pack_module()

            real_replace = os.replace
            swaps = []

            def replace_until_killed(source, target) -> None:
                # The kill lands before the restore's swap.
                swaps.append(target)
                if len(swaps) > 2:
                    raise KeyboardInterrupt
                real_replace(source, target)

            with mock.patch.object(os, "replace", side_effect=replace_until_killed):
                with self.assertRaises(KeyboardInterrupt):
                    pack["built_with"](manifest, b"linux root", lambda: (_ for _ in ()).throw(KeyboardInterrupt()))
            self.assertEqual(manifest.read_bytes(), b"linux root")
            self.assertEqual(pack["built_with"](manifest, b"windows root", lambda: 0), 0)
            self.assertEqual(manifest.read_bytes(), b"windows root")
            self.assertEqual(sorted(p.name for p in Path(scratch).iterdir()), ["oa-engine.json"])


class RootFolder(unittest.TestCase):
    def run_root(self, out: Path) -> subprocess.CompletedProcess:
        return subprocess.run([sys.executable, "-I", str(HERE / "pack.py"), "root", str(out / ".." / "no-build"), str(out)],
                              capture_output=True, text=True)

    def test_a_root_it_wrote_is_not_refused_and_a_failed_run_keeps_it(self) -> None:
        with tempfile.TemporaryDirectory() as scratch:
            root = stage_root(Path(scratch), "Echo Poet Ltd")
            result = self.run_root(root)
            self.assertNotEqual(result.returncode, 0)
            self.assertNotIn("not empty", result.stderr)
            self.assertTrue((root / "echo-poet-provider.exe").is_file())
            self.assertFalse(root.with_name(root.name + ".pack-partial").exists())

    def test_a_failed_run_leaves_no_half_root_the_next_run_refuses(self) -> None:
        """The engine is pinned, then the provider fails to build: ROOT stays
        absent and the next run meets the same failure."""
        with tempfile.TemporaryDirectory() as scratch:
            scratch = Path(scratch)
            example = scratch / "example"
            shutil.copytree(HERE / "manifest", example / "manifest")
            (example / "go.mod").write_text("module broken\n\ngo 1.22\n", encoding="utf-8")
            (example / "cmd" / "broken-provider").mkdir(parents=True)
            (example / "cmd" / "broken-provider" / "main.go").write_text("package main\n\nfunc main( {\n", encoding="utf-8")
            built = scratch / "built"
            built.mkdir()
            (built / "engine-template.exe").write_bytes(b"MZ engine")
            (built / "engine-template-words.txt").write_text("Hello.\n", encoding="utf-8")
            root = scratch / "engine-template"
            for _ in range(2):
                result = subprocess.run([sys.executable, "-I", str(HERE / "pack.py"), "root", "--example", str(example),
                                         str(built), str(root)], capture_output=True, text=True)
                self.assertNotEqual(result.returncode, 0)
                self.assertNotIn("not empty", result.stderr)
                self.assertIn("did not build", result.stderr)
                self.assertFalse(root.exists())
                self.assertFalse(root.with_name(root.name + ".pack-partial").exists())

    def test_another_folder_is_refused(self) -> None:
        with tempfile.TemporaryDirectory() as scratch:
            root = stage_root(Path(scratch), "Echo Poet Ltd")
            (root / "notes.txt").write_text("mine", encoding="utf-8")
            result = self.run_root(root)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("not empty", result.stderr)
            self.assertTrue((root / "notes.txt").is_file())


if __name__ == "__main__":
    unittest.main()


@unittest.skipUnless(shutil.which("go"), "Go is not installed")
class RootProgramName(unittest.TestCase):
    def test_linux_root_declares_the_program_it_carries(self) -> None:
        with tempfile.TemporaryDirectory() as scratch:
            example = Path(scratch) / "example"
            package = example / "manifest"
            package.mkdir(parents=True)
            (example / "go.mod").write_text("module example.test/provider\n\ngo 1.22\n", encoding="utf-8")
            (example / "cmd" / "example-provider").mkdir(parents=True)
            (example / "cmd" / "example-provider" / "main.go").write_text("package main\n\nfunc main() {}\n", encoding="utf-8")
            archive = Path(scratch) / "engine-linux-x64.zip"
            archive.write_bytes(b"engine")
            pin = {"name": archive.name, "size": 6, "sha256": hashlib.sha256(b"engine").hexdigest()}
            (package / "oa-engine.json").write_text(json.dumps({"name": "example", "uses": ["abstraction.resource/leases@1"], "builds": [
                {"os": "linux", "arch": "x64", "bundle": pin}]}), encoding="utf-8")
            (package / "declaration.json").write_text(json.dumps({"program": "example-provider.exe", "providers": []}),
                                                      encoding="utf-8")
            (package / "models.json").write_text("[]", encoding="utf-8")
            root = Path(scratch) / "root"
            done = subprocess.run([sys.executable, "-I", str(HERE / "pack.py"), "root", "--example", str(example),
                                   "--archive", str(archive), "--os", "linux", str(root)],
                                  capture_output=True, text=True)
            self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
            declared = json.loads((root / "declaration.json").read_text(encoding="utf-8"))["program"]
            self.assertEqual(declared, "example-provider")
            self.assertTrue((root / declared).is_file())
            self.assertFalse((root / "example-provider.exe").exists())
            listed = (root / "SHA256SUMS").read_text(encoding="utf-8")
            self.assertIn("  example-provider\n", listed)
            pinned = json.loads((root / "oa-engine.json").read_text(encoding="utf-8"))["package_files"]
            for name in ("declaration.json", "models.json"):
                self.assertEqual(pinned[name], hashlib.sha256((root / name).read_bytes()).hexdigest(), name)
            self.assertIn("  %s\n" % "oa-engine.json", listed)
            source = json.loads((package / "oa-engine.json").read_text(encoding="utf-8"))["package_files"]
            self.assertNotEqual(source["declaration.json"], pinned["declaration.json"])

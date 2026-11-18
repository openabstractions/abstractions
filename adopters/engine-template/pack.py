#!/usr/bin/env python3
"""Pack a built engine into an engine package folder.

usage: pack.py BUILT PACKAGE [--manifest oa-engine.json] [--build OS-ARCH-BACKEND]
       pack.py root [--example DIR] (BUILT | --archive ZIP) [--os windows --arch x64] ROOT
       pack.py seal --signed PROGRAM [--receipt signatures.json] ROOT
       pack.py installer ROOT OUT [--version X.Y.Z] [--upgrade-code GUID] [--min-core X.Y.Z] [--license FILE] [--about URL]
                         [--actions DLL]

root writes the package root a person's OpenAbstractions installs from an
example folder (by default this one): DIR/go.mod and DIR/cmd/<program>
hold the provider's source, and DIR/manifest its oa-engine.json,
declaration.json and models.json. A folder in the earlier layout holds the
source in DIR/provider and the three files in DIR/provider/package. With
BUILT, root pins the engine build in the manifest, which
the provider builds in. With --archive, the manifest pins the archive, and
root checks it by name, size and SHA-256. The root holds the provider, the
manifest, declaration.json, models.json, the engine and SHA256SUMS.
seal puts the signed provider into ROOT and writes SHA256SUMS anew.
installer builds OUT/OpenAbstractions-for-<engine>-<version>.msi from
package.wxs with the WiX tool (wix 5, with WixToolset.UI.wixext). The MSI
places ROOT in the installed OpenAbstractions' tools/engines/<ROOT's folder
name>. Its update and removal move a provider program that is running aside,
and the runtime answers the next call with the new one (package_aside.wxi).
installer takes those steps, package_actions.dll, from --actions, else from
the installed OpenAbstractions' tools folder, else it compiles
actions/package_actions.c with the newest Visual Studio C++ tools on the
computer. It prints which one it took and refuses a DLL whose steps version
differs from its own.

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
import os
import re
import uuid
import subprocess
from pathlib import Path


def vcs_flag(env):
    """The -buildvcs flag of a provider build: a release build stamps its commit into the program and
    fails without one; any other build carries no stamp."""
    return "-buildvcs=true" if env.get("OA_RELEASE_BUILD") == "1" else "-buildvcs=false"

HERE = Path(__file__).resolve().parent
# The example folder: this file's own, or its parent when this file sits in
# the example's package/ folder.
EXAMPLE = HERE.parent if HERE.name == "package" and (HERE.parent / "manifest").is_dir() else HERE
# The installer's WiX source: in package/ beside the manifest, or beside
# this file.
WXS = next((p for p in (EXAMPLE / "package" / "package.wxs", HERE / "package.wxs") if p.is_file()), HERE / "package.wxs")


def example_layout(example: Path) -> tuple[Path, str, Path]:
    """The module folder, the provider's build target and the manifest folder
    of an example folder: manifest/ and one cmd/<program>/ beside go.mod, or
    provider/ with provider/package/ in the earlier layout."""
    if (example / "manifest" / "oa-engine.json").is_file():
        programs = sorted(p.name for p in (example / "cmd").iterdir() if p.is_dir()) if (example / "cmd").is_dir() else []
        if len(programs) != 1:
            raise SystemExit("pack: %s/cmd holds %d programs; an engine package has one provider program" % (example, len(programs)))
        return example, "./cmd/" + programs[0], example / "manifest"
    return example / "provider", ".", example / "provider" / "package"


MANIFEST = example_layout(EXAMPLE)[2] / "oa-engine.json"


# A core contract's wire name, as oa-engine.json's serves spells it.
CONTRACT = re.compile(r"abstraction\.[a-z0-9-]+/[a-z0-9-]+@[1-9][0-9]*")


def check_uses(manifest: dict, where: str, known=None) -> list[str]:
    """The core contracts the manifest's uses names. A manifest without uses,
    with more than 64 names or with a name not spelled as serves spells one
    is refused; with known, a name outside it is refused too."""
    uses = manifest.get("uses")
    if not isinstance(uses, list) or not uses:
        raise SystemExit("pack: %s names no uses: list the core contracts the package calls, as serves spells them" % where)
    if len(uses) > 64:
        raise SystemExit("pack: %s names %d contracts in uses; at most 64" % (where, len(uses)))
    for name in uses:
        if not isinstance(name, str) or not CONTRACT.fullmatch(name):
            raise SystemExit("pack: %s uses %r, which is no contract name such as abstraction.resource/leases@1" % (where, name))
        if known is not None and name not in known:
            raise SystemExit("pack: %s uses %s, which no OpenAbstractions contract defines" % (where, name))
    return uses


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
    if sys.argv[1:2] == ["root"]:
        return root(sys.argv[2:])
    if sys.argv[1:2] == ["installer"]:
        return installer(sys.argv[2:])
    if sys.argv[1:2] == ["seal"]:
        return seal(sys.argv[2:])
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("built", type=Path)
    parser.add_argument("package", type=Path)
    parser.add_argument("--manifest", type=Path, default=MANIFEST)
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


GOARCH = {"x64": "amd64", "arm64": "arm64"}


def sha256(path: Path) -> str:
    return pin(path)[1]


def write_sums(out: Path) -> list[str]:
    names = sorted(p.relative_to(out).as_posix() for p in out.rglob("*") if p.is_file() and p.name != "SHA256SUMS")
    (out / "SHA256SUMS").write_text("".join(f"{sha256(out / n)}  {n}\n" for n in names), encoding="utf-8", newline="\n")
    return names


def pinned_archive(manifest: dict, os_name: str, arch: str) -> dict:
    for build in manifest["builds"]:
        if build["os"] == os_name and build["arch"] == arch:
            for key in ("bundle", "archive"):
                if key in build:
                    return build[key]
    raise SystemExit("pack: the manifest pins no archive for %s/%s" % (os_name, arch))


def written_root(folder: Path) -> bool:
    """A folder pack.py root wrote: its SHA256SUMS lists every other file in it."""
    sums = folder / "SHA256SUMS"
    if not sums.is_file():
        return False
    listed = {line.partition("  ")[2] for line in sums.read_text(encoding="utf-8").splitlines() if line}
    present = {p.relative_to(folder).as_posix() for p in folder.rglob("*") if not p.is_dir()} - {"SHA256SUMS"}
    return listed == present


def program_for(declared: str, os_name: str) -> str:
    """The program file name the root carries on os_name: the declared name with
    ".exe" on Windows and without it elsewhere."""
    stem = declared[:-4] if declared.lower().endswith(".exe") else declared
    return stem + ".exe" if os_name == "windows" else stem


PACKAGE_FILES = ("declaration.json", "models.json")


def pin_package_files(package: Path) -> bool:
    """Write the SHA-256 of package's declaration.json and models.json into its
    oa-engine.json as package_files; True when the manifest changed. A person's
    OpenAbstractions lets a root in their own folder start without asking only
    while both files match."""
    manifest_file = package / "oa-engine.json"
    text = manifest_file.read_text(encoding="utf-8")
    manifest = json.loads(text)
    manifest["package_files"] = {name: sha256(package / name) for name in PACKAGE_FILES if (package / name).is_file()}
    pinned = json.dumps(manifest, indent=2, ensure_ascii=False) + "\n"
    if pinned == text:
        return False
    manifest_file.write_text(pinned, encoding="utf-8", newline="\n")
    return True


def built_with(manifest_file: Path, manifest: bytes, build) -> int:
    """Run build while manifest_file holds manifest, the root's own
    oa-engine.json, so the provider embeds the manifest its root carries;
    manifest_file holds its own bytes again afterwards. Its own bytes wait
    beside it during the build, and a build killed before the restore is
    restored at the next call."""
    kept = manifest_file.with_name(manifest_file.name + ".own")
    if kept.is_file():
        swap_in(manifest_file, kept.read_bytes())
        kept.unlink()
    own = manifest_file.read_bytes()
    if own == manifest:
        return build()
    swap_in(kept, own)
    swap_in(manifest_file, manifest)
    try:
        return build()
    finally:
        swap_in(manifest_file, own)
        kept.unlink()


def swap_in(path: Path, data: bytes) -> None:
    """Write data beside path and swap it in whole."""
    beside = path.with_name(path.name + ".writing")
    beside.write_bytes(data)
    os.replace(beside, path)


def root(argv: list[str]) -> int:
    """Write the package root of an example folder."""
    parser = argparse.ArgumentParser(prog="pack.py root")
    parser.add_argument("--example", type=Path, default=EXAMPLE)
    parser.add_argument("--archive", "--bundle", dest="archive", type=Path)
    parser.add_argument("--manifest", type=Path, help="must equal the example's manifest/oa-engine.json")
    parser.add_argument("--os", default="windows")
    parser.add_argument("--arch", default="x64")
    parser.add_argument("paths", type=Path, nargs="+", help="[BUILT] ROOT")
    args = parser.parse_args(argv)
    provider, target, package = example_layout(args.example.resolve())
    manifest_file = package / "oa-engine.json"
    if pin_package_files(package):
        print("pack: %s now pins the SHA-256 of %s" % (manifest_file, " and ".join(PACKAGE_FILES)))
    check_uses(json.loads(manifest_file.read_text(encoding="utf-8")), str(manifest_file))
    if args.manifest and args.manifest.read_bytes() != manifest_file.read_bytes():
        raise SystemExit("pack: %s differs from %s, the manifest the provider embeds" % (args.manifest, manifest_file))
    if (args.archive is None) == (len(args.paths) != 2) or len(args.paths) > 2:
        raise SystemExit("pack: give either BUILT and ROOT, or --archive ZIP and ROOT")
    out = args.paths[-1].resolve()
    if out.exists() and any(out.iterdir()) and not written_root(out):
        raise SystemExit("pack: %s is not empty, and it is no package root pack.py wrote; name an empty or new folder" % out)
    # The root is written beside ROOT and takes its place only when it is
    # whole: a failed run leaves ROOT as it was.
    work = out.with_name(out.name + ".pack-partial")
    if work.exists():
        shutil.rmtree(work)
    work.mkdir(parents=True)
    try:
        if args.archive is None:
            # The engine build and its pins; the pinned manifest goes back beside
            # the provider's source, which builds it in.
            status = subprocess.run([sys.executable, "-I", str(Path(__file__).resolve()), str(args.paths[0]), str(work),
                                     "--manifest", str(manifest_file)]).returncode
            if status != 0:
                return status
            shutil.copyfile(work / "oa-engine.json", manifest_file)
        else:
            archive = args.archive.resolve()
            pinned = pinned_archive(json.loads(manifest_file.read_text(encoding="utf-8")), args.os, args.arch)
            if archive.name != pinned["name"]:
                raise SystemExit("pack: the archive is named %s; the manifest pins %s" % (archive.name, pinned["name"]))
            size, digest = pin(archive)
            if size != pinned["size"] or digest != pinned["sha256"]:
                raise SystemExit("pack: %s is %d bytes, sha256 %s; the manifest pins %d bytes, sha256 %s"
                                 % (archive, size, digest, pinned["size"], pinned["sha256"]))
            shutil.copyfile(archive, work / archive.name)
            shutil.copyfile(manifest_file, work / "oa-engine.json")
        declaration = json.loads((package / "declaration.json").read_text(encoding="utf-8"))
        declared = declaration["program"]
        program = declaration["program"] = program_for(declared, args.os)
        shutil.copyfile(package / "models.json", work / "models.json")
        if declaration["program"] == declared:
            # Byte for byte, so the root matches the SHA-256 oa-engine.json pins.
            shutil.copyfile(package / "declaration.json", work / "declaration.json")
        else:
            (work / "declaration.json").write_text(json.dumps(declaration, indent=2) + "\n", encoding="utf-8", newline="\n")
            # The root's manifest pins the declaration this root carries.
            pin_package_files(work)
        env = dict(os.environ, GOOS=args.os, GOARCH=GOARCH[args.arch], CGO_ENABLED="0")
        status = built_with(manifest_file, (work / "oa-engine.json").read_bytes(), lambda: subprocess.run(
            ["go", "-C", str(provider), "build", "-trimpath", vcs_flag(env), "-ldflags=-s -w",
             "-o", str(work / program), target], env=env).returncode)
        if status != 0:
            print("pack: the provider did not build", file=sys.stderr)
            return status
        names = write_sums(work)
        for name in names:
            print("%12d  %s" % ((work / name).stat().st_size, name))
        if out.exists():
            shutil.rmtree(out)
        work.rename(out)
    finally:
        if work.exists():
            shutil.rmtree(work)
    print("pack: check the root with: openabstractions engine check %s" % out)
    return 0


def seal(argv: list[str], receipt_required: bool = False) -> int:
    """Put the signed copy of the root's program into ROOT and write SHA256SUMS anew. Every
    other file must still match the SHA256SUMS pack wrote. With --receipt, the signing step's
    signatures.json must record the program SHA256SUMS lists as its unsigned input and the
    signed copy as its output."""
    parser = argparse.ArgumentParser(prog="pack.py seal")
    parser.add_argument("--signed", required=True, type=Path)
    parser.add_argument("--receipt", required=receipt_required, type=Path,
                        help="signatures.json of the signing step: member, unsigned_sha256 and sha256 per program")
    parser.add_argument("package", type=Path)
    args = parser.parse_args(argv)
    out = args.package.resolve()
    listed = {}
    for line in (out / "SHA256SUMS").read_text(encoding="utf-8").splitlines():
        digest, _, name = line.partition("  ")
        listed[name] = digest
    present = sorted(p.relative_to(out).as_posix() for p in out.rglob("*") if p.is_file() and p.name != "SHA256SUMS")
    if sorted(listed) != present:
        raise SystemExit("pack: %s holds %s; its SHA256SUMS lists %s" % (out, present, sorted(listed)))
    program = json.loads((out / "declaration.json").read_text(encoding="utf-8"))["program"]
    if args.signed.name != program:
        raise SystemExit("pack: the signed program is %s; the declaration names %s" % (args.signed.name, program))
    for name in present:
        if name != program and sha256(out / name) != listed[name]:
            raise SystemExit("pack: %s changed since pack wrote SHA256SUMS" % name)
    if args.receipt is not None:
        proofs = json.loads(args.receipt.read_text(encoding="utf-8"))
        rows = [row for row in (proofs if isinstance(proofs, list) else proofs.get("programs", []))
                if isinstance(row, dict) and row.get("member") == "%s/%s" % (out.name, program)]
        if len(rows) != 1:
            raise SystemExit("pack: the signing receipt records no single %s/%s" % (out.name, program))
        if rows[0].get("unsigned_sha256") != listed[program]:
            raise SystemExit("pack: the signed %s was made from another program than the one this root holds" % program)
        if rows[0].get("sha256") != sha256(args.signed):
            raise SystemExit("pack: %s differs from the signed program the receipt records" % args.signed)
    shutil.copyfile(args.signed, out / program)
    write_sums(out)
    print("sealed %s with %s" % (out, program))
    return 0


# The OpenAbstractions installer's UpgradeCode: a package finds the installed
# OpenAbstractions by it and compares its version with --min-core.
CORE_UPGRADE = "CEEF6550-5E44-4E83-8E18-A855C9D941CA"
TITLE_PREFIX = "OpenAbstractions for "
FOLDER_NAME = re.compile(r"[a-z0-9][a-z0-9._-]{0,63}")
GUID = re.compile(r"[0-9A-Fa-f]{8}(-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}")
VERSION = re.compile(r"\d+\.\d+\.\d+")
# Upgrade codes made from a package name derive from this one.
UPGRADE_NAMESPACE = uuid.UUID("6f1c4d2e-9a7b-5e30-8c41-2b5d7e9f0a13")


# The web address an installer shows for its maker, by the publisher
# oa-engine.json names; any other publisher's installer shows none.


def rtf(text: str) -> str:
    body = text.replace("\\", "\\\\").replace("{", "\\{").replace("}", "\\}")
    body = "".join(c if ord(c) < 128 else "\\u%d?" % (ord(c) if ord(c) < 32768 else ord(c) - 65536) for c in body)
    return "{\\rtf1\\ansi\\deff0{\\fonttbl{\\f0 Segoe UI;}}\\fs18 " + body.replace("\n", "\\par\n") + "}"


# The steps version of package_actions.dll that package.wxs and
# package_aside.wxi call (PackageActionsVersion in package_actions.c).
ACTIONS_VERSION = 2
NO_ACTIONS = ("pack: the installer needs its package steps: install OpenAbstractions 0.9.1 first, which carries them, "
              "or else the Visual Studio C++ tools (x64), which build them")


def vcvars64() -> Path | None:
    """The newest Visual Studio x64 developer environment script, or None."""
    found: list[Path] = []
    for variable, default in (("ProgramFiles", r"C:\Program Files"), ("ProgramFiles(x86)", r"C:\Program Files (x86)")):
        found += (Path(os.environ.get(variable, default)) / "Microsoft Visual Studio").glob("*/*/VC/Auxiliary/Build/vcvars64.bat")
    return sorted(found)[-1] if found else None


def installed_tools() -> list[Path]:
    """The tools folders the installed OpenAbstractions records, the account's first."""
    if os.name != "nt":
        return []
    import winreg
    found = []
    for hive, view in ((winreg.HKEY_CURRENT_USER, 0), (winreg.HKEY_LOCAL_MACHINE, winreg.KEY_WOW64_64KEY)):
        try:
            with winreg.OpenKey(hive, r"Software\OpenAbstractions\Abstraction", 0, winreg.KEY_READ | view) as key:
                value, _ = winreg.QueryValueEx(key, "tools")
        except OSError:
            continue
        if isinstance(value, str) and value:
            found.append(Path(value))
    return found


def actions_version(dll: Path):
    """The steps version dll exports, or None when it exports none or does not load."""
    import ctypes
    try:
        library = ctypes.WinDLL(str(dll))
    except OSError:
        return None
    try:
        entry = getattr(library, "PackageActionsVersion", None)
        return int(entry()) if entry is not None else None
    finally:
        ctypes.windll.kernel32.FreeLibrary.argtypes = [ctypes.c_void_p]
        ctypes.windll.kernel32.FreeLibrary(library._handle)


def find_actions(given: Path | None, out: Path, tools=None, compiler=None) -> Path:
    """package_actions.dll from --actions, the installed OpenAbstractions or a local
    Visual Studio build, in that order, with its steps version checked."""
    tools, compiler = tools or installed_tools, compiler or vcvars64
    if given is not None:
        dll, where = given.resolve(), "given with --actions"
        if not dll.is_file():
            raise SystemExit("pack: %s is no file" % dll)
    else:
        dll = next((folder / "package_actions.dll" for folder in tools() if (folder / "package_actions.dll").is_file()), None)
        where = "from the installed OpenAbstractions"
        if dll is None:
            vcvars = compiler()
            if vcvars is None:
                raise SystemExit(NO_ACTIONS)
            dll, where = build_actions(out, vcvars), "built here with the Visual Studio C++ tools"
    version = actions_version(dll)
    if version != ACTIONS_VERSION:
        raise SystemExit("pack: %s has package steps version %s, and this pack.py builds installers for version %d"
                         % (dll, "none" if version is None else version, ACTIONS_VERSION))
    print("pack: package steps %s, %s" % (dll, where))
    return dll


def actions_header() -> Path:
    """helper_aside.h: beside the actions where the kit is published, or in apps/ of the
    folder OA_CORE_INSTALLER names, the installer folder of the OpenAbstractions source."""
    named = os.environ.get("OA_CORE_INSTALLER", "")
    for folder in [HERE / "actions"] + ([Path(named) / "apps"] if named else []):
        if (folder / "helper_aside.h").is_file():
            return folder
    raise SystemExit("pack: helper_aside.h is missing from %s; set OA_CORE_INSTALLER to the source's installer folder"
                     % (HERE / "actions"))


def build_actions(out: Path, vcvars: Path) -> Path:
    """Compile actions/package_actions.c into out/actions/package_actions.dll."""
    folder = out / "actions"
    folder.mkdir(parents=True, exist_ok=True)
    dll = folder / "package_actions.dll"
    script = folder / "build.cmd"
    script.write_text('@echo off\r\ncall "%s" >nul || exit /b 1\r\n'
                      'cl /nologo /W4 /WX /O1 /MT /LD /DOA_ASIDE_PACKAGE_ONLY /I"%s" "%s" /Fe"%s" /Fo"%s" /link /NOIMPLIB msi.lib\r\n'
                      % (vcvars, actions_header(), actions_header() / "package_actions.c", dll, folder / "package_actions.obj"), encoding="ascii")
    done = subprocess.run(["cmd.exe", "/c", str(script)], cwd=folder, capture_output=True, text=True)
    if done.returncode != 0 or not dll.is_file():
        raise SystemExit("pack: the package steps did not build:\n%s%s" % (done.stdout, done.stderr))
    return dll


def installer(argv: list[str]) -> int:
    """Build the MSI of one package root."""
    parser = argparse.ArgumentParser(prog="pack.py installer")
    parser.add_argument("root", type=Path)
    parser.add_argument("out", type=Path)
    parser.add_argument("--version", help="the package version, X.Y.Z; the version oa-engine.json gives when omitted")
    parser.add_argument("--upgrade-code", help="a GUID every version of the package keeps")
    parser.add_argument("--min-core", default="0.9.1", help="the oldest OpenAbstractions that reads the package")
    parser.add_argument("--license", type=Path, help="the licence the installer shows, .rtf or plain text")
    parser.add_argument("--about", default="", help="the https:// address Windows shows as the package's support link")
    parser.add_argument("--actions", type=Path, help="the package_actions.dll to carry; the installed OpenAbstractions' when omitted")
    parser.add_argument("--wix", default="wix")
    parser.add_argument("--ext", default="WixToolset.UI.wixext")
    args = parser.parse_args(argv)
    root, out = args.root.resolve(), args.out.resolve()
    if args.version is None:
        args.version = json.loads((root / "oa-engine.json").read_text(encoding="utf-8")).get("version", "")
    if not VERSION.fullmatch(args.version):
        raise SystemExit("pack: --version is X.Y.Z, three numbers, as Windows Installer stamps it")
    if not VERSION.fullmatch(args.min_core):
        raise SystemExit("pack: --min-core is X.Y.Z")
    if not FOLDER_NAME.fullmatch(root.name):
        raise SystemExit("pack: name the root folder in lower-case letters, digits, '.', '_' and '-': it is the folder under tools\\engines")
    manifest = json.loads((root / "oa-engine.json").read_text(encoding="utf-8"))
    title = manifest.get("title", "")
    if not isinstance(title, str) or not title.startswith(TITLE_PREFIX) or not title[len(TITLE_PREFIX):].strip():
        raise SystemExit('pack: the title in oa-engine.json is "%s<engine>"' % TITLE_PREFIX)
    engine = title[len(TITLE_PREFIX):].strip()
    program = json.loads((root / "declaration.json").read_text(encoding="utf-8")).get("program", "")
    if not program or Path(program).name != program or not (root / program).is_file():
        raise SystemExit("pack: declaration.json names a program the root does not hold")
    for line in (root / "SHA256SUMS").read_text(encoding="utf-8").splitlines():
        digest, _, name = line.partition("  ")
        if not (root / name).is_file() or sha256(root / name) != digest:
            raise SystemExit("pack: %s differs from SHA256SUMS" % name)
    upgrade = args.upgrade_code
    if upgrade is None:
        upgrade = str(uuid.uuid5(UPGRADE_NAMESPACE, manifest["name"]))
        print("pack: UpgradeCode %s, made from the name %s; every later version must keep it, so keep the name"
              % (upgrade.upper(), manifest["name"]))
    if not GUID.fullmatch(upgrade.strip("{}")):
        raise SystemExit("pack: --upgrade-code is a GUID")
    out.mkdir(parents=True, exist_ok=True)
    payload = out / "payload" / "tools" / "engines" / root.name
    if payload.exists():
        shutil.rmtree(payload)
    shutil.copytree(root, payload)
    licence = out / "license.rtf"
    if args.license is None:
        licence.write_text(rtf("OpenAbstractions for %s %s" % (engine, args.version)), encoding="ascii")
    elif args.license.suffix.lower() == ".rtf":
        if args.license.resolve() != licence:
            shutil.copyfile(args.license, licence)
    else:
        licence.write_text(rtf(args.license.read_text(encoding="utf-8")), encoding="ascii")
    msi = out / ("OpenAbstractions-for-%s-%s.msi" % (engine.replace(" ", "-"), args.version))
    publisher = manifest.get("publisher", "")
    if not isinstance(publisher, str) or not publisher.strip():
        raise SystemExit("pack: oa-engine.json names no publisher; the installer shows it as the maker")
    about = args.about
    if about and not about.startswith("https://"):
        raise SystemExit("pack: the support address is an https:// address")
    actions = find_actions(args.actions, out)
    defines = {"ActionsDll": str(actions), "Version": args.version, "Title": engine, "UpgradeCode": upgrade.strip("{}").upper(),
               "MinCore": args.min_core, "CoreUpgradeCode": CORE_UPGRADE, "PackageName": root.name, "PackageProgram": program,
               "Manufacturer": publisher.strip(), "AboutURL": about}
    command = [args.wix, "build", "-arch", "x64", "-bindpath", str(out), "-bindpath", str(WXS.parent),
               "-bindpath", "package=%s%s" % (out, os.sep),
               *[x for key, value in defines.items() for x in ("-d", "%s=%s" % (key, value))],
               "-ext", args.ext, "-o", str(msi), str(WXS)]
    print(" ".join(command))
    if subprocess.run(command, cwd=out).returncode:
        return 1
    print("pack: wrote %s, %d bytes, unsigned" % (msi, msi.stat().st_size))
    return 0


if __name__ == "__main__":
    sys.exit(main())

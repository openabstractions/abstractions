"""Build OA's llama-server from the pinned llama.cpp source and OA's patch.

Phases, each a subcommand:

  materialize  Check the source archive against upstream/SOURCE.json, extract it
               into a new folder with no link, device or path escape, prove the
               tree equals the upstream commit's, apply the patch series, prove
               the patched tree, and place OA's generated loan receiver and its
               handle primitives from this checkout. Runs nothing from the
               source.
  build        Configure and build the pinned target for Windows x64 Vulkan,
               Linux x64 Vulkan, or macOS arm64 Metal on the matching host.
               OpenSSL, BoringSSL, the web UI, OpenMP and LLGuidance are off.
  bundle       Pack the pinned outputs and llama.cpp's licence text into one
               flat stored ZIP with fixed times (the build ZIP) and write its
               receipt. Signing comes before this phase in the release build;
               the receipt records each file as it is packed.
  repin        Write the build ZIP's receipt into the provider's engine
               package manifest (manifest/oa-engine.json) and derive
               the installer's engine bundle from it with the pinned Visual
               C++ runtime (installer/modelhost_engine.py). The release build
               runs it after signing, so the package pins the signed bytes.

The archive is untrusted until materialize has proved it; the patch and the
OA headers are this checkout's. See README.md.
"""

import argparse
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import shutil
import stat
import subprocess
import sys
import tarfile
import zipfile


HERE = Path(__file__).resolve().parent
# The repository files the build reads: this checkout's root, or, in the
# adopter's own repository, the copies the split puts under .installer/core.
CHECKOUT = HERE / ".installer" / "core" if (HERE / ".installer" / "core").is_dir() else HERE.parent.parent
INPUTS = HERE / "native-inputs.json"
UPSTREAM = HERE / "upstream"
SOURCE = UPSTREAM / "SOURCE.json"
PATCH_NAME = re.compile(r"[0-9]{4}-[a-z0-9-]+\.patch\Z")
SHA = re.compile(r"[0-9a-f]{64}\Z")
GIT_SHA = re.compile(r"[0-9a-f]{40}\Z")
ZIP_TIME = (1980, 1, 1, 0, 0, 0)
# The build ZIP, and the chat engine package the repin phase writes.
BUILD_ZIP = "llama-b13171-oa.3-build-win-vulkan-x64.zip"
PACKAGE_VERSION = "b13171-oa.3"
# The Linux x64 CPU server: one ZIP is both its build archive and its bundle.
LINUX_ZIP = "llama-b13171-oa.3-linux-cpu-x64.zip"
LINUX_REVIEW = "research/security-reviews/llama.cpp-b13171-linux-cpu-x64.md"
MANIFEST = HERE / "manifest" / "oa-engine.json"

# posix_native.py: the shared native recipe beside the pack tool, in the
# checkout or under .installer/core.
sys.path[:0] = [str(CHECKOUT / "adopters" / "engine-template"), str(CHECKOUT / "scripts")]
import posix_native  # noqa: E402


class Refused(ValueError):
    """An input differs from its pin."""


def strict_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise Refused("duplicate key in native-inputs.json: " + key)
        result[key] = value
    return result


def source_pins(path: Path = SOURCE) -> tuple:
    """The upstream source and the patch series of upstream/SOURCE.json, as the
    recipe's upstream and oa_delta sections. oa_delta's sha256 is the SHA-256
    of the series' pin lines, one "<sha256>  <file>" per patch in order."""
    value = json.loads(Path(path).read_text(encoding="utf-8"), object_pairs_hook=strict_object)
    patches = value.get("patches")
    if (value.get("schema") != 1 or not isinstance(patches, list) or not patches
            or not all(isinstance(p, dict) and set(p) == {"file", "sha256"} and PATCH_NAME.fullmatch(p.get("file", ""))
                       and SHA.fullmatch(p.get("sha256", "")) for p in patches)
            or [p["file"] for p in patches] != sorted(p["file"] for p in patches)):
        raise Refused("upstream/SOURCE.json names no ordered series of NNNN-<purpose>.patch files by SHA-256")
    upstream = {"url": value.get("repository"), "release": value.get("tag"), "commit": value.get("commit", ""),
                "tree": value.get("tree", ""), "source_archive": value.get("archive")}
    lines = "".join("%s  %s\n" % (p["sha256"], p["file"]) for p in patches)
    delta = {"series": patches, "sha256": hashlib.sha256(lines.encode("utf-8")).hexdigest(),
             "expected_tree": value.get("patched_tree", ""), "files_changed": value.get("files_changed")}
    return upstream, delta


def inputs(path: Path = INPUTS, source: Path = SOURCE) -> dict:
    value = json.loads(Path(path).read_text(encoding="utf-8"), object_pairs_hook=strict_object)
    if "upstream" in value or "oa_delta" in value:
        raise Refused("native-inputs.json names the source; upstream/SOURCE.json holds it")
    value["upstream"], value["oa_delta"] = source_pins(source)
    upstream, delta, oa, build = value["upstream"], value["oa_delta"], value.get("oa_inputs"), value.get("build")
    archive = upstream.get("source_archive") if isinstance(upstream, dict) else None
    if (value.get("schema") != 1 or not isinstance(archive, dict)
            or not GIT_SHA.fullmatch(upstream.get("commit", "")) or not GIT_SHA.fullmatch(upstream.get("tree", ""))
            or not SHA.fullmatch(archive.get("sha256", "")) or type(archive.get("size")) is not int
            or not re.fullmatch(r"[A-Za-z0-9._-]+", archive.get("name", "")) or not re.fullmatch(r"[A-Za-z0-9._-]+", archive.get("top", ""))
            or not GIT_SHA.fullmatch(delta.get("expected_tree", ""))
            or not isinstance(oa, list) or not oa
            or not isinstance(build, dict) or not isinstance(build.get("cmake"), list) or not isinstance(build.get("targets"), list)
            or not isinstance(build.get("outputs"), list) or not isinstance(build.get("licences"), list)):
        raise Refused("native-inputs.json is not the schema 1 llama.cpp recipe")
    for licence in build["licences"]:
        if (not isinstance(licence, dict) or set(licence) != {"source", "name"} or not safe_relative(licence["source"])
                or not re.fullmatch(r"[A-Za-z0-9._-]+\.txt", licence["name"])):
            raise Refused("a licence entry is not one source path and one flat .txt name")
    for entry in oa:
        if (not isinstance(entry, dict) or set(entry) != {"source", "dest"}
                or not safe_relative(entry["source"]) or not safe_relative(entry["dest"])):
            raise Refused("an OA input names a path outside its root")
    check_flags(build["cmake"])
    return value


def check_flags(flags) -> None:
    for flag in flags:
        if not isinstance(flag, str) or not re.fullmatch(r"-D[A-Z0-9_]+=[A-Za-z0-9_.-]*", flag):
            raise Refused("a CMake flag is not a plain -DNAME=VALUE: %r" % (flag,))


def safe_relative(name) -> bool:
    if not isinstance(name, str) or not name or "\\" in name or ":" in name:
        return False
    parts = PurePosixPath(name).parts
    return not PurePosixPath(name).is_absolute() and all(p not in ("", ".", "..") for p in parts)


def measured(path: Path) -> tuple:
    digest, size = hashlib.sha256(), 0
    with Path(path).open("rb") as stream:
        for block in iter(lambda: stream.read(1 << 20), b""):
            digest.update(block)
            size += len(block)
    return size, digest.hexdigest()


# --- the source archive ---------------------------------------------------

def check_archive(archive: Path, pin: dict) -> None:
    archive = Path(archive)
    want = pin["upstream"]["source_archive"]
    if archive.name != want["name"] or not archive.is_file() or measured(archive) != (want["size"], want["sha256"]):
        raise Refused("the source archive differs from the pinned " + want["name"])


def extract(archive: Path, dest: Path, top: str) -> Path:
    """Extract regular files and folders under top into dest, which must not
    exist. A link, a device, an absolute or escaping name, a name outside top
    and a .git folder are refused before anything is written. Executable bits
    follow the archive; nothing else of its metadata is kept."""
    dest = Path(dest)
    if dest.exists():
        raise Refused("the extraction folder exists already: %s" % dest)
    with tarfile.open(archive, "r:gz") as tar:
        members = tar.getmembers()
        for m in members:
            name = m.name.rstrip("/")
            parts = PurePosixPath(name).parts
            if not (m.isfile() or m.isdir()) or not safe_relative(name) or parts[0] != top:
                raise Refused("the archive holds an entry it may not: %r" % (m.name,))
            if ".git" in parts[1:]:
                raise Refused("the archive holds a .git entry: %r" % (m.name,))
        dest.mkdir(parents=True)
        for m in members:
            target = dest.joinpath(*PurePosixPath(m.name.rstrip("/")).parts)
            if m.isdir():
                target.mkdir(parents=True, exist_ok=True)
                continue
            target.parent.mkdir(parents=True, exist_ok=True)
            source = tar.extractfile(m)
            with target.open("xb") as out:
                shutil.copyfileobj(source, out)
            if m.mode & 0o111:
                target.chmod(target.stat().st_mode | stat.S_IXUSR)
    return dest / top


def git_tree(root: Path, executable: set | None) -> str:
    """The Git tree id of root's files: blobs by content, modes 100644 or
    100755 (an executable mode on disk when executable is None, otherwise a
    slash-separated relative path in executable)."""
    root = Path(root)

    def tree(folder: Path, rel: str) -> bytes:
        entries = []
        for child in folder.iterdir():
            name = child.name
            path = rel + name
            if child.is_symlink():
                raise Refused("the tree holds a link: " + path)
            if child.is_dir():
                if not any(child.iterdir()):
                    if executable is None:
                        raise Refused("an empty directory is outside the pinned tree: " + path)
                    continue
                entries.append((name + "/", b"40000 " + name.encode() + b"\0" + tree(child, path + "/")))
            elif child.is_file():
                data = child.read_bytes()
                blob = hashlib.sha1(b"blob %d\0" % len(data) + data).digest()
                is_executable = child.stat().st_mode & stat.S_IXUSR if executable is None else path in executable
                mode = b"100755" if is_executable else b"100644"
                entries.append((name, mode + b" " + name.encode() + b"\0" + blob))
            else:
                raise Refused("the tree holds no file or folder at " + path)
        body = b"".join(e for _, e in sorted(entries, key=lambda item: item[0].encode()))
        return hashlib.sha1(b"tree %d\0" % len(body) + body).digest()

    return tree(root, "").hex()


def executable_paths(archive: Path, top: str) -> set:
    with tarfile.open(archive, "r:gz") as tar:
        return {m.name[len(top) + 1:] for m in tar.getmembers() if m.isfile() and m.mode & 0o111}


def materialize(archive: Path, work: Path, git: Path, checkout: Path, pin: dict) -> dict:
    """Prove and patch the source in work/src and place OA's headers in
    work/oa-include. Answers the materialize receipt."""
    work, checkout = Path(work), Path(checkout)
    check_archive(archive, pin)
    top = pin["upstream"]["source_archive"]["top"]
    executable = executable_paths(archive, top)
    extracted = extract(archive, work / "extract", top)
    source = work / "src"
    extracted.rename(source)
    (work / "extract").rmdir()
    if git_tree(source, executable) != pin["upstream"]["tree"]:
        raise Refused("the extracted source is not the tree of commit " + pin["upstream"]["commit"])
    series = [UPSTREAM / p["file"] for p in pin["oa_delta"]["series"]]
    for patch, want in zip(series, pin["oa_delta"]["series"]):
        if not patch.is_file() or measured(patch)[1] != want["sha256"]:
            raise Refused("%s differs from its pin in upstream/SOURCE.json" % want["file"])
    git = Path(git)
    if not git.is_absolute() or not git.is_file():
        raise Refused("--git must name the git executable by its absolute path")
    env = {"PATH": "", "SystemRoot": os.environ.get("SystemRoot", ""), "GIT_CONFIG_NOSYSTEM": "1",
           "GIT_CONFIG_GLOBAL": os.devnull, "HOME": str(work), "GIT_CEILING_DIRECTORIES": str(work)}
    for patch in series:
        subprocess.run([str(git), "apply", "--check", "-p1", "--whitespace=error-all", str(patch)], cwd=source, env=env, check=True)
        subprocess.run([str(git), "apply", "-p1", "--whitespace=error-all", str(patch)], cwd=source, env=env, check=True)
    patched = git_tree(source, executable)
    if patched != pin["oa_delta"]["expected_tree"]:
        raise Refused("the patched source is the tree %s, not the expected tree %s" % (patched, pin["oa_delta"]["expected_tree"]))
    placed = stage(work, checkout, pin["oa_inputs"])
    receipt = {"schema": 1, "phase": "materialize", "archive": pin["upstream"]["source_archive"],
               "commit": pin["upstream"]["commit"], "tree": pin["upstream"]["tree"],
               "patch": pin["oa_delta"], "oa_inputs": placed}
    (work / "materialize-receipt.json").write_text(json.dumps(receipt, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    return receipt


def stage(work: Path, checkout: Path, entries: list) -> list:
    """Copy this checkout's inputs to their places under work and answer each
    as placed, by size and SHA-256."""
    placed = []
    for entry in entries:
        src = Path(checkout).joinpath(*PurePosixPath(entry["source"]).parts)
        dst = Path(work).joinpath(*PurePosixPath(entry["dest"]).parts)
        dst.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(src, dst)
        size, digest = measured(dst)
        placed.append({"source": entry["source"], "dest": entry["dest"], "size": size, "sha256": digest})
    return placed


# --- the build ------------------------------------------------------------

def build_info(pin: dict) -> list:
    """llama.cpp's build number and commit as the program reports them
    (--version): the upstream release and OA's package version. Explicit,
    so CMake never reads them from the git repository around the work
    folder."""
    release = pin["upstream"]["release"]
    if not re.fullmatch(r"b[0-9]+", release):
        raise Refused("the upstream release is not bNNNN: %r" % (release,))
    return ["-DLLAMA_BUILD_NUMBER=" + release[1:], "-DLLAMA_BUILD_COMMIT=" + PACKAGE_VERSION]


def cmake_arguments(work: Path, pin: dict) -> list:
    include = (Path(work) / "oa-include").as_posix()
    return list(pin["build"]["cmake"]) + build_info(pin) + ["-DLLAMA_OA_INCLUDE=" + include]


def build_script(work: Path, pin: dict, vcvars: Path, cmake: Path, vulkan_sdk: Path) -> str:
    """The .bat the Windows recipe runs: vcvars64 by absolute path, then CMake
    with Ninja. Paths are quoted; nothing is read from the source's folder
    but CMake's own input."""
    work = Path(work)
    for tool in (vcvars, cmake, vulkan_sdk):
        if not Path(tool).is_absolute():
            raise Refused("build tools are named by absolute path: %s" % tool)
    if Path(vulkan_sdk).name != pin["build"]["vulkan_sdk"]:
        raise Refused("the Vulkan SDK is not the pinned " + pin["build"]["vulkan_sdk"])
    configure = " ".join(['"%s"' % cmake, "-S", '"%s"' % (work / "src"), "-B", '"%s"' % (work / "build"),
                          "-G", "Ninja", "-DCMAKE_BUILD_TYPE=Release"] + ['"%s"' % a for a in cmake_arguments(work, pin)])
    targets = " ".join(pin["build"]["targets"])
    return "\r\n".join([
        "@echo off",
        'cd /d "%s"' % work,
        'call "%s" >nul || exit /b 1' % vcvars,
        'set "VULKAN_SDK=%s"' % vulkan_sdk,
        'set "PATH=%s\\Bin;%%PATH%%"' % vulkan_sdk,
        configure + " || exit /b 1",
        '"%s" --build "%s" --target %s || exit /b 1' % (cmake, work / "build", targets),
        "exit /b 0", ""])


def build(work: Path, pin: dict, vcvars: Path, cmake: Path, vulkan_sdk: Path) -> None:
    work = Path(work)
    script = work / "build-native.bat"
    script.write_text(build_script(work, pin, vcvars, cmake, vulkan_sdk), encoding="utf-8", newline="")
    subprocess.run(["cmd.exe", "/d", "/c", str(script)], check=True)


def verify_native_tree(source, pin, _receipt):
    if git_tree(source, None) != pin["oa_delta"]["expected_tree"]:
        raise Refused("the current source differs from the pinned patched llama.cpp tree")


def build_posix(args, pin):
    windows_flags = ("-DGGML_VULKAN=", "-DGGML_NATIVE=", "-DGGML_BACKEND_DL=",
                     "-DGGML_CPU_ALL_VARIANTS=", "-DGGML_OPENMP=")
    flags = [flag for flag in cmake_arguments(args.work.resolve(), pin) if not flag.startswith(windows_flags)]
    posix_native.build(args, pin, flags, "llama-server", checkout=CHECKOUT, verify_source=verify_native_tree)


# --- the bundle -----------------------------------------------------------

def bundle(work: Path, name: str, pin: dict) -> dict:
    """Pack the pinned outputs from build/bin and the licence texts from src
    into work/name: entries sorted, stored, 1980 times, mode 0644. Answers the
    receipt, also written beside."""
    work = Path(work)
    if not re.fullmatch(r"[A-Za-z0-9._-]+\.zip", name):
        raise Refused("the bundle name is one flat .zip name")
    folder = work / "build" / "bin"
    outputs = sorted(pin["build"]["outputs"])
    present = sorted(p.name for p in folder.iterdir() if p.is_file() and (p.suffix.lower() in (".exe", ".dll")))
    if present != outputs:
        raise Refused("the build's programs and libraries differ from the pinned outputs: %s" % sorted(set(present) ^ set(outputs)))
    entries = [(output, folder / output) for output in outputs]
    entries += [(l["name"], (work / "src").joinpath(*PurePosixPath(l["source"]).parts)) for l in pin["build"]["licences"]]
    files = []
    target = work / name
    with zipfile.ZipFile(target, "x", compression=zipfile.ZIP_STORED) as zf:
        for output, path in sorted(entries):
            data = path.read_bytes()
            info = zipfile.ZipInfo(output, date_time=ZIP_TIME)
            info.external_attr = 0o100644 << 16
            info.create_system = 3
            zf.writestr(info, data)
            files.append({"path": output, "size_bytes": len(data), "sha256": hashlib.sha256(data).hexdigest()})
    size, digest = measured(target)
    receipt = {"schema": 1, "derivation": "sorted-root-zip-stored-1980-unix0644-v1",
               "source": {"commit": pin["upstream"]["commit"], "archive_sha256": pin["upstream"]["source_archive"]["sha256"],
                          "patch_sha256": pin["oa_delta"]["sha256"], "patched_tree": pin["oa_delta"]["expected_tree"]},
               "bundle": {"name": name, "size_bytes": size, "sha256": digest}, "files": files}
    (work / (name[:-4] + ".receipt.json")).write_text(json.dumps(receipt, sort_keys=True, separators=(",", ":")) + "\n", encoding="utf-8")
    return receipt


def pack_linux(work: Path, pin: dict, manifest: Path = MANIFEST, recipe: Path = None) -> dict:
    """Pack the Linux CPU build's llama-server (mode 0755) and llama.cpp's
    licence text into work/LINUX_ZIP, sorted, stored, 1980 times, and pin it
    as the package's linux/x64 build and, when recipe names native-inputs.json,
    as its linux_cpu bundle. The ZIP links only the C and C++
    runtimes the system carries, so it is both the archive and the bundle."""
    work = Path(work)
    program = work / "build" / "bin" / "llama-server"
    if not program.is_file() or program.is_symlink():
        raise Refused("build the Linux CPU server into --work first")
    entries = [("llama-server", program, 0o755)]
    entries += [(l["name"], (work / "src").joinpath(*PurePosixPath(l["source"]).parts), 0o644) for l in pin["build"]["licences"]]
    target = work / LINUX_ZIP
    if target.exists():
        target.unlink()
    files = []
    with zipfile.ZipFile(target, "x", compression=zipfile.ZIP_STORED) as zf:
        for name, path, mode in sorted(entries):
            data = path.read_bytes()
            info = zipfile.ZipInfo(name, date_time=ZIP_TIME)
            info.external_attr = (0o100000 | mode) << 16
            info.create_system = 3
            zf.writestr(info, data)
            files.append({"path": name, "size": len(data), "sha256": hashlib.sha256(data).hexdigest()})
    size, digest = measured(target)
    value = json.loads(Path(manifest).read_text(encoding="utf-8"), object_pairs_hook=strict_object)
    build = {"os": "linux", "arch": "x64", "backend": "cpu", "program": "llama-server", "files": files,
             "archive": {"name": LINUX_ZIP, "size": size, "sha256": digest, "source_commit": pin["upstream"]["commit"]},
             "bundle": {"name": LINUX_ZIP, "size": size, "sha256": digest},
             "review": LINUX_REVIEW}
    value["builds"] = [b for b in value["builds"] if (b["os"], b["arch"]) != ("linux", "x64")] + [build]
    Path(manifest).write_text(json.dumps(value, indent=2) + "\n", encoding="utf-8", newline="\n")
    if recipe is not None:
        recorded = json.loads(Path(recipe).read_text(encoding="utf-8"), object_pairs_hook=strict_object)
        recorded["linux_cpu"]["bundle"] = {"name": LINUX_ZIP, "size": size, "sha256": digest}
        Path(recipe).write_text(json.dumps(recorded, indent=2) + "\n", encoding="utf-8", newline="\n")
    return build


def repin(work: Path, runtime: Path, manifest: Path = MANIFEST) -> dict:
    """Pin the chat engine package to the build ZIP in work and derive the
    installer's engine bundle beside it.

    The package's version becomes PACKAGE_VERSION, its archive the build ZIP
    (no URL: the release build makes it), its files the receipt's, and its
    bundle the installer ZIP that installer/modelhost_engine.py derives from
    the build ZIP and the package's pinned Visual C++ runtime, read from
    runtime (the toolchain's VC\\Redist\\MSVC\\<version>\\x64\\<folder>).
    The weights part takes loans (KIT-PK3) and every other field stays."""
    sys.path.insert(0, str(CHECKOUT / "installer"))
    import modelhost_engine as engine  # noqa: E402
    work = Path(work)
    receipt = json.loads((work / (BUILD_ZIP[:-4] + ".receipt.json")).read_text(encoding="utf-8"))
    archive = work / BUILD_ZIP
    if receipt["bundle"]["name"] != BUILD_ZIP or measured(archive) != (receipt["bundle"]["size_bytes"], receipt["bundle"]["sha256"]):
        raise Refused("the build ZIP differs from its receipt")
    pin = inputs()
    if receipt["source"] != {"commit": pin["upstream"]["commit"], "archive_sha256": pin["upstream"]["source_archive"]["sha256"],
                             "patch_sha256": pin["oa_delta"]["sha256"], "patched_tree": pin["oa_delta"]["expected_tree"]}:
        raise Refused("the build ZIP was built from another recipe")
    value = json.loads(Path(manifest).read_text(encoding="utf-8"), object_pairs_hook=strict_object)
    build = next(b for b in value["builds"] if (b["os"], b["arch"]) == ("windows", "x64"))
    runtime_pins = build["runtime"]["files"]
    files = [{"path": f["path"], "size": f["size_bytes"], "sha256": f["sha256"]} for f in receipt["files"]]
    identity = {"schema": 1, "release": PACKAGE_VERSION, "program": build["program"],
                "archive": {"name": BUILD_ZIP, "url": "", "source_commit": pin["upstream"]["commit"],
                            "size_bytes": receipt["bundle"]["size_bytes"], "sha256": receipt["bundle"]["sha256"]},
                "bundle": {"name": engine.BUNDLE_NAME, "size_bytes": 0, "sha256": ""},
                "files": [{"path": f["path"], "size_bytes": f["size"], "sha256": f["sha256"]} for f in files + runtime_pins],
                "runtime": {key: build["runtime"][key] for key in ("name", "version", "folder")}}
    identity["runtime"]["files"] = [f["path"] for f in runtime_pins]
    packed = engine.pack_bundle(archive, identity, engine.runtime_bytes(runtime, identity))
    identity["bundle"]["size_bytes"], identity["bundle"]["sha256"] = len(packed), hashlib.sha256(packed).hexdigest()
    engine.pin_document(identity)
    engine.derive(archive, work / engine.BUNDLE_NAME, work / engine.RECEIPT_NAME, identity, runtime)
    value["version"] = PACKAGE_VERSION
    value["binding"]["reason"] = "OA's llama-server binds its own socket path; E2's OA IPC package replaces it"
    build["files"] = files
    build["archive"] = {"name": BUILD_ZIP, "size": receipt["bundle"]["size_bytes"], "sha256": receipt["bundle"]["sha256"],
                        "source_commit": pin["upstream"]["commit"]}
    build["bundle"] = {"name": engine.BUNDLE_NAME, "size": identity["bundle"]["size_bytes"], "sha256": identity["bundle"]["sha256"]}
    build.pop("excluded", None)
    for part in value["parts"]:
        if part["role"] == "weights":
            part["loans"] = ["device:vk_nt", "mapping", "promise", "path"]
    value.setdefault("profile", {})["slot_state"] = "target+draft-inline"
    value["profile"]["prefill_share"] = True
    Path(manifest).write_text(json.dumps(value, indent=2) + "\n", encoding="utf-8", newline="\n")
    return identity


def main(argv=None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = parser.add_subparsers(dest="phase", required=True)
    m = sub.add_parser("materialize")
    m.add_argument("--archive", required=True, type=Path)
    m.add_argument("--work", required=True, type=Path)
    m.add_argument("--git", required=True, type=Path)
    m.add_argument("--checkout", default=CHECKOUT, type=Path)
    b = sub.add_parser("build")
    posix_native.add_build_arguments(b)
    b.add_argument("--backend", default="vulkan", choices=("vulkan", "cpu"),
                   help="the server's backend; cpu is the Linux x64 server with no GPU")
    z = sub.add_parser("bundle")
    z.add_argument("--work", required=True, type=Path)
    z.add_argument("--name", default=BUILD_ZIP)
    k = sub.add_parser("pack-linux", help="pack and pin the Linux x64 CPU server")
    k.add_argument("--work", required=True, type=Path)
    k.add_argument("--manifest", default=MANIFEST, type=Path)
    k.add_argument("--recipe", type=Path, help="a copy of native-inputs.json whose linux_cpu bundle takes the new pin")
    r = sub.add_parser("repin")
    r.add_argument("--work", required=True, type=Path)
    r.add_argument("--runtime", required=True, type=Path)
    r.add_argument("--manifest", default=MANIFEST, type=Path)
    args = parser.parse_args(argv)
    pin = inputs()
    try:
        if args.phase == "materialize":
            materialize(args.archive.resolve(), args.work.resolve(), args.git, args.checkout.resolve(), pin)
        elif args.phase == "build":
            if args.backend == "cpu":
                if args.platform != "linux-x64":
                    b.error("--backend cpu is the Linux x64 server build")
                build_posix(args, pin)
            elif args.platform == "windows-x64":
                build(args.work.resolve(), pin, *posix_native.windows_tool_arguments(b, args))
            else:
                build_posix(args, pin)
        elif args.phase == "pack-linux":
            print(json.dumps(pack_linux(args.work.resolve(), pin, args.manifest.resolve(), args.recipe and args.recipe.resolve())["bundle"]))
        elif args.phase == "bundle":
            print(json.dumps(bundle(args.work.resolve(), args.name, pin)["bundle"]))
        else:
            print(json.dumps(repin(args.work.resolve(), args.runtime.resolve(), args.manifest.resolve())["bundle"]))
    except (Refused, posix_native.Refused) as error:
        print("build_native: refused: %s" % error, file=sys.stderr)
        return 3
    return 0


if __name__ == "__main__":
    sys.exit(main())

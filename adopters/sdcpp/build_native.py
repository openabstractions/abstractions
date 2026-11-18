"""Build OA's sd-server from the pinned stable-diffusion.cpp source and the patch series.

Phases, each a subcommand:

  materialize  Export each pinned commit's raw blobs from its own fetched
               repository (ls-tree and cat-file, no attribute or filter), into
               a new folder with no link or path escape, prove each submodule's tree and the
               superproject's tree with its submodule commits, apply
               the patch series of upstream/, prove the patched tree, and place OA's
               headers and the engine's sources (engine/) from this
               checkout. Runs nothing from the source.
  build        Configure and build the pinned target for Windows x64 Vulkan,
               Linux x64 Vulkan, or macOS arm64 Metal on the matching host.
               On Windows the project is WORK/oa-engine/, which wraps the patched
               tree and adds sd-oa-engine beside sd-server. The web frontend
               is off.
  bundle       Pack the pinned outputs and the two licence texts into one flat
               stored ZIP with fixed times and write its receipt. Signing comes
               before this phase in the release build.

The repositories are untrusted until materialize has proved their trees; the
patches and the OA headers are this checkout's. See README.md.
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
NAME = re.compile(r"[A-Za-z0-9._-]+\Z")
ZIP_TIME = (1980, 1, 1, 0, 0, 0)

# The Windows recipe runs from this folder alone; the Linux and macOS recipe
# reads the shared posix_native.py beside the pack tool.
posix_native = None
POSIX_SUPPORT = CHECKOUT / "adopters" / "engine-template"
if (POSIX_SUPPORT / "posix_native.py").is_file():
    sys.path[:0] = [str(POSIX_SUPPORT), str(CHECKOUT / "scripts")]
    import posix_native  # noqa: E402


class Refused(ValueError):
    """An input differs from its pin."""


BUILD_REFUSALS = (Refused,) if posix_native is None else (Refused, posix_native.Refused)


def strict_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise Refused("duplicate key in native-inputs.json: " + key)
        result[key] = value
    return result


def safe_relative(name) -> bool:
    if not isinstance(name, str) or not name or "\\" in name or ":" in name:
        return False
    parts = PurePosixPath(name).parts
    return not PurePosixPath(name).is_absolute() and all(p not in ("", ".", "..") for p in parts)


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
    upstream = {"url": value.get("repository"), "release": value.get("tag"), "repository": value.get("bare_repository", ""),
                "commit": value.get("commit", ""), "tree": value.get("tree", ""),
                "submodules": value.get("submodules"), "left_out": value.get("left_out")}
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
    if (value.get("schema") != 1 or not isinstance(upstream, dict)
            or not GIT_SHA.fullmatch(upstream.get("commit", "")) or not GIT_SHA.fullmatch(upstream.get("tree", ""))
            or not NAME.fullmatch(upstream.get("repository", "")) or not isinstance(upstream.get("submodules"), list)
            or not isinstance(upstream.get("left_out"), list)
            or not GIT_SHA.fullmatch(delta.get("expected_tree", ""))
            or not isinstance(oa, list) or not oa
            or not isinstance(build, dict) or not isinstance(build.get("cmake"), list) or not isinstance(build.get("targets"), list)
            or not isinstance(build.get("outputs"), list) or not isinstance(build.get("licences"), list)
            or not NAME.fullmatch(build.get("bundle", "")) or not build["bundle"].endswith(".zip")):
        raise Refused("native-inputs.json is not the schema 1 stable-diffusion.cpp recipe")
    for sub in upstream["submodules"]:
        if (not isinstance(sub, dict) or not safe_relative(sub.get("path")) or not NAME.fullmatch(sub.get("repository", ""))
                or not GIT_SHA.fullmatch(sub.get("commit", "")) or not GIT_SHA.fullmatch(sub.get("tree", ""))):
            raise Refused("a submodule pin is not path, repository, commit and tree")
    for sub in upstream["left_out"]:
        if not isinstance(sub, dict) or not safe_relative(sub.get("path")) or not GIT_SHA.fullmatch(sub.get("commit", "")):
            raise Refused("a left-out submodule is not path and commit")
    for entry in oa:
        if (not isinstance(entry, dict) or set(entry) != {"source", "dest"}
                or not safe_relative(entry["source"]) or not safe_relative(entry["dest"])):
            raise Refused("an OA input names a path outside its root")
    for flag in build["cmake"]:
        if not isinstance(flag, str) or not re.fullmatch(r"-D[A-Z0-9_]+=[A-Za-z0-9_./-]*", flag):
            raise Refused("a CMake flag is not a plain -DNAME=VALUE: %r" % (flag,))
    for licence in build["licences"]:
        if not isinstance(licence, dict) or set(licence) != {"source", "name"} or not safe_relative(licence["source"]) or not NAME.fullmatch(licence["name"]):
            raise Refused("a licence entry is not source and name")
    return value


def measured(path: Path) -> tuple:
    digest, size = hashlib.sha256(), 0
    with Path(path).open("rb") as stream:
        for block in iter(lambda: stream.read(1 << 20), b""):
            digest.update(block)
            size += len(block)
    return size, digest.hexdigest()


# --- the sources ----------------------------------------------------------

def git_env(home: Path) -> dict:
    """Git with no system or global configuration and no repository search
    above home."""
    return {"PATH": "", "SystemRoot": os.environ.get("SystemRoot", ""), "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_CONFIG_GLOBAL": os.devnull, "HOME": str(home), "GIT_CEILING_DIRECTORIES": str(home)}


# The core settings a bare repository made by `git init --bare` carries; any
# other section or key (filter.*, include, includeIf, hooksPath, fsmonitor,
# sshCommand, remote.*) is refused before git reads the repository.
SAFE_CORE = {"repositoryformatversion", "filemode", "bare", "symlinks", "ignorecase", "precomposeunicode",
             "logallrefupdates"}


def check_repository(repository: Path) -> None:
    """Refuse a fetched repository that could make git run or rewrite
    anything: an info/attributes file, or a config beyond SAFE_CORE."""
    repository = Path(repository)
    if not (repository / "objects").is_dir() or not (repository / "config").is_file():
        raise Refused("%s is not a bare repository" % repository)
    if (repository / "info" / "attributes").exists():
        raise Refused("%s carries info/attributes" % repository)
    section = None
    for raw in (repository / "config").read_text(encoding="utf-8").splitlines():
        line = raw.strip()
        if not line or line[0] in "#;":
            continue
        if line.startswith("["):
            section = line.strip("[]").strip().lower()
            if section != "core":
                raise Refused("%s's config has the section [%s]" % (repository, section))
            continue
        key = line.split("=", 1)[0].strip().lower()
        if section != "core" or key not in SAFE_CORE:
            raise Refused("%s's config sets %s.%s" % (repository, section, key))


def export(git: Path, repository: Path, commit: str, dest: Path, home: Path, left_out: list = ()) -> tuple:
    """Write commit's tree from repository's object store into dest, which
    must exist and be empty: each blob's raw bytes as git stores them, read
    with ls-tree and cat-file --batch, so no attribute, filter or conversion
    applies. The object store checks each object's id against its content.
    A symbolic link is written nowhere: one the pin leaves out by path is
    recorded for the tree proof, and any other is refused, as are an
    absolute or escaping name, a .git entry and any other mode; a gitlink
    (a submodule) is left to the tree proof. Answers the executable paths
    and the left-out links' targets, slash-separated, relative to dest."""
    check_repository(repository)
    dest = Path(dest)
    if not dest.is_dir() or any(dest.iterdir()):
        raise Refused("the export folder is not a new empty folder: %s" % dest)
    base = [str(git), "--git-dir", str(repository)]
    env = git_env(home)
    listing = subprocess.run(base + ["ls-tree", "-r", "-z", "--full-tree", commit], env=env, check=True,
                             capture_output=True).stdout
    entries = []
    for record in listing.split(b"\0"):
        if not record:
            continue
        meta, _, name = record.partition(b"\t")
        mode, kind, sha = meta.decode("ascii").split(" ")
        path = name.decode("utf-8")
        if not safe_relative(path) or ".git" in PurePosixPath(path).parts:
            raise Refused("the tree holds an entry it may not: %r" % (path,))
        if mode == "160000" and kind == "commit":
            continue
        if mode not in ("100644", "100755", "120000") or kind != "blob" or not GIT_SHA.fullmatch(sha):
            raise Refused("the tree holds an entry of mode %s at %r" % (mode, path))
        if mode == "120000" and path not in left_out:
            raise Refused("the tree holds a link it may not: %r" % (path,))
        entries.append((mode, sha, path))
    request = b"".join(sha.encode("ascii") + b"\n" for _, sha, _ in entries)
    stream = subprocess.run(base + ["cat-file", "--batch"], input=request, env=env, check=True,
                            capture_output=True).stdout
    executable, links, at = set(), {}, 0
    for mode, sha, path in entries:
        end = stream.index(b"\n", at)
        got, kind, size = stream[at:end].decode("ascii").split(" ")
        if got != sha or kind != "blob":
            raise Refused("cat-file answered %s %s for %s" % (got, kind, sha))
        data = stream[end + 1:end + 1 + int(size)]
        at = end + 1 + int(size) + 1
        if mode == "120000":
            links[path] = data.decode("utf-8")
            continue
        target = dest.joinpath(*PurePosixPath(path).parts)
        target.parent.mkdir(parents=True, exist_ok=True)
        with target.open("xb") as out:
            out.write(data)
        if mode == "100755":
            executable.add(path)
            if os.name == "posix":
                target.chmod(target.stat().st_mode | stat.S_IXUSR)
    return executable, links


def git_tree(root: Path, executable: set | None, gitlinks: dict = None, links: dict = None) -> str:
    """The Git tree id of root's files: blobs by content, modes 100644 or
    100755 (a path in executable), a gitlink entry for each path in gitlinks
    (its folder's content is proved on its own and left out here) and a
    symbolic link entry for each path in links, which is not on disk. If
    executable is None, use each regular file's on-disk owner execute bit."""
    root, gitlinks, links = Path(root), dict(gitlinks or {}), dict(links or {})

    def blob(data: bytes) -> bytes:
        return hashlib.sha1(b"blob %d\0" % len(data) + data).digest()

    def tree(folder: Path, rel: str) -> bytes:
        entries = []
        here = {p[len(rel):]: c for p, c in gitlinks.items() if p.startswith(rel) and "/" not in p[len(rel):]}
        for name, commit in here.items():
            entries.append((name, b"160000 " + name.encode() + b"\0" + bytes.fromhex(commit)))
        linked = set()
        for p, target in links.items():
            if p.startswith(rel) and "/" not in p[len(rel):]:
                name = p[len(rel):]
                linked.add(name)
                entries.append((name, b"120000 " + name.encode() + b"\0" + blob(target.encode())))
        for child in (folder.iterdir() if folder.is_dir() else []):
            name = child.name
            path = rel + name
            if name in here:
                continue
            if name in linked:
                raise Refused("the tree holds a file where a link is pinned: " + path)
            if child.is_symlink():
                raise Refused("the tree holds a link: " + path)
            if child.is_dir():
                if not any(child.iterdir()) and not any(g.startswith(path + "/") for g in list(gitlinks) + list(links)):
                    if executable is None:
                        raise Refused("an empty directory is outside the pinned tree: " + path)
                    continue
                entries.append((name + "/", b"40000 " + name.encode() + b"\0" + tree(child, path + "/")))
            elif child.is_file():
                data = child.read_bytes()
                is_executable = child.stat().st_mode & stat.S_IXUSR if executable is None else path in executable
                mode = b"100755" if is_executable else b"100644"
                entries.append((name, mode + b" " + name.encode() + b"\0" + blob(data)))
            else:
                raise Refused("the tree holds no file or folder at " + path)
        body = b"".join(e for _, e in sorted(entries, key=lambda item: item[0].encode()))
        return hashlib.sha1(b"tree %d\0" % len(body) + body).digest()

    return tree(root, "").hex()


def materialize(sources: Path, work: Path, git: Path, checkout: Path, pin: dict) -> dict:
    """Prove and patch the source in work/src and place OA's headers in
    work/oa-include. Answers the materialize receipt."""
    sources, work, checkout, git = Path(sources), Path(work), Path(checkout), Path(git)
    if not git.is_absolute() or not git.is_file():
        raise Refused("--git must name the git executable by its absolute path")
    series = [UPSTREAM / p["file"] for p in pin["oa_delta"]["series"]]
    for patch, want in zip(series, pin["oa_delta"]["series"]):
        if not patch.is_file() or measured(patch)[1] != want["sha256"]:
            raise Refused("%s differs from its pin in upstream/SOURCE.json" % want["file"])
    upstream = pin["upstream"]
    source = work / "src"
    source.mkdir(parents=True)
    executable, top_links = export(git, sources / upstream["repository"], upstream["commit"], source, work,
                                   upstream.get("links_left_out", []))
    source_links = {".": top_links}
    gitlinks = {s["path"]: s["commit"] for s in upstream["submodules"] + upstream["left_out"]}
    proved = []
    for sub in upstream["submodules"]:
        folder = source.joinpath(*PurePosixPath(sub["path"]).parts)
        if folder.exists() and any(folder.iterdir()):
            raise Refused("the superproject holds files at its submodule path " + sub["path"])
        folder.mkdir(parents=True, exist_ok=True)
        own, own_links = export(git, sources / sub["repository"], sub["commit"], folder, work,
                                sub.get("links_left_out", []))
        source_links[sub["path"]] = own_links
        if git_tree(folder, own, None, own_links) != sub["tree"]:
            raise Refused("the exported %s is not the tree of commit %s" % (sub["path"], sub["commit"]))
        executable |= {sub["path"] + "/" + p for p in own}
        proved.append(sub)
    if git_tree(source, executable, gitlinks, top_links) != upstream["tree"]:
        raise Refused("the exported source is not the tree of commit " + upstream["commit"])
    env = git_env(work)
    for patch in series:
        subprocess.run([str(git), "apply", "--check", "-p1", "--whitespace=error-all", str(patch)], cwd=source, env=env, check=True)
        subprocess.run([str(git), "apply", "-p1", "--whitespace=error-all", str(patch)], cwd=source, env=env, check=True)
    patched = git_tree(source, executable, gitlinks, top_links)
    if patched != pin["oa_delta"]["expected_tree"]:
        raise Refused("the patched source is tree %s, not the expected %s" % (patched, pin["oa_delta"]["expected_tree"]))
    placed = []
    for entry in pin["oa_inputs"]:
        src = checkout.joinpath(*PurePosixPath(entry["source"]).parts)
        dst = work.joinpath(*PurePosixPath(entry["dest"]).parts)
        dst.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(src, dst)
        size, digest = measured(dst)
        placed.append({"source": entry["source"], "dest": entry["dest"], "size": size, "sha256": digest})
    receipt = {"schema": 1, "phase": "materialize", "commit": upstream["commit"], "tree": upstream["tree"],
               "submodules": proved, "left_out": upstream["left_out"], "patch": pin["oa_delta"], "oa_inputs": placed}
    if os.name == "posix":
        # The link targets are virtual tree entries and will be proved again
        # against the pinned Git trees without writing links to disk.
        receipt["source_links"] = source_links
    (work / "materialize-receipt.json").write_text(json.dumps(receipt, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    return receipt


# --- the build ------------------------------------------------------------

def cmake_arguments(work: Path, pin: dict) -> list:
    include = (Path(work) / "oa-include").as_posix()
    return list(pin["build"]["cmake"]) + ["-DSD_OA_INCLUDE=" + include]


def build_script(work: Path, pin: dict, vcvars: Path, cmake: Path, vulkan_sdk: Path) -> str:
    """The .bat the Windows recipe runs: vcvars64 by absolute path, then CMake
    with Ninja and cl. The project is work/oa-engine, which adds the patched
    tree work/src unchanged and builds sd-oa-engine beside sd-server. Paths
    are quoted; nothing is read from the source's folder but CMake's own
    input."""
    work = Path(work)
    for tool in (vcvars, cmake, vulkan_sdk):
        if not Path(tool).is_absolute():
            raise Refused("build tools are named by absolute path: %s" % tool)
    if Path(vulkan_sdk).name != pin["build"]["vulkan_sdk"]:
        raise Refused("the Vulkan SDK is not the pinned " + pin["build"]["vulkan_sdk"])
    configure = " ".join(['"%s"' % cmake, "-S", '"%s"' % (work / "oa-engine"), "-B", '"%s"' % (work / "build"),
                          "-G", "Ninja", "-DCMAKE_BUILD_TYPE=Release", "-DCMAKE_C_COMPILER=cl.exe",
                          "-DCMAKE_CXX_COMPILER=cl.exe", '"-DCMAKE_CXX_FLAGS=/bigobj"']
                         + ['"%s"' % a for a in cmake_arguments(work, pin)
                            + ["-DSD_SOURCE=" + (work / "src").as_posix()]])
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


def verify_native_tree(source, pin, receipt):
    upstream = pin["upstream"]
    submodules, left_out = upstream["submodules"], upstream["left_out"]
    link_paths = {".": upstream.get("links_left_out", [])}
    link_paths.update({sub["path"]: sub.get("links_left_out", []) for sub in submodules})
    source_links = receipt.get("source_links")
    if not isinstance(source_links, dict) or source_links.keys() != link_paths.keys() or any(
        not isinstance(source_links[name], dict) or source_links[name].keys() != set(paths)
        or any(not isinstance(target, str) for target in source_links[name].values())
        for name, paths in link_paths.items()
    ):
        raise Refused("the materialized symlink roster differs from the pinned source; materialize again on this host")

    for omitted in left_out:
        if os.path.lexists(source / omitted["path"]):
            raise Refused("an omitted submodule is present: " + omitted["path"])
    for sub in submodules:
        folder = source / sub["path"]
        if folder.is_symlink() or not folder.is_dir() or git_tree(folder, None, links=source_links[sub["path"]]) != sub["tree"]:
            raise Refused("the current submodule differs from its pinned tree: " + sub["path"])
    gitlinks = {sub["path"]: sub["commit"] for sub in submodules + left_out}
    if git_tree(source, None, gitlinks=gitlinks, links=source_links["."]) != pin["oa_delta"]["expected_tree"]:
        raise Refused("the current source differs from the pinned patched stable-diffusion.cpp tree")


def build_posix(args, pin):
    windows_flags = ("-DSD_VULKAN=", "-DSD_BUILD_SHARED_LIBS=", "-DSD_BUILD_SHARED_GGML_LIB=",
                     "-DGGML_NATIVE=", "-DGGML_BACKEND_DL=", "-DGGML_CPU_ALL_VARIANTS=")
    flags = [flag for flag in cmake_arguments(args.work.resolve(), pin) if not flag.startswith(windows_flags)]
    flags += ["-DSD_BUILD_SHARED_LIBS=OFF", "-DSD_BUILD_SHARED_GGML_LIB=OFF", "-DSD_WEBP=OFF", "-DSD_WEBM=OFF",
              "-DSD_BUILD_EXAMPLES=ON"]
    flags += ["-DSD_VULKAN=ON", "-DSD_METAL=OFF"] if args.platform == "linux-x64" else ["-DSD_VULKAN=OFF", "-DSD_METAL=ON"]
    posix_native.build(args, pin, flags, "sd-server", checkout=CHECKOUT, verify_source=verify_native_tree)


# --- the bundle -----------------------------------------------------------

def bundle(work: Path, pin: dict) -> dict:
    """Pack the pinned outputs from build/bin and the licence texts from src
    into work/<bundle>: entries sorted, stored, 1980 times, mode 0644.
    Answers the receipt, also written beside."""
    work = Path(work)
    name = pin["build"]["bundle"]
    folder = work / "build" / "bin"
    outputs = sorted(pin["build"]["outputs"])
    present = sorted(p.name for p in folder.iterdir() if p.is_file() and p.suffix.lower() in (".exe", ".dll"))
    if present != outputs:
        raise Refused("the build's programs and libraries differ from the pinned outputs: %s" % sorted(set(present) ^ set(outputs)))
    entries = [(o, folder / o) for o in outputs]
    entries += [(l["name"], (work / "src").joinpath(*PurePosixPath(l["source"]).parts)) for l in pin["build"]["licences"]]
    entries.sort()
    files = []
    target = work / name
    with zipfile.ZipFile(target, "x", compression=zipfile.ZIP_STORED) as zf:
        for entry, path in entries:
            data = path.read_bytes()
            info = zipfile.ZipInfo(entry, date_time=ZIP_TIME)
            info.external_attr = 0o100644 << 16
            info.create_system = 3
            zf.writestr(info, data)
            files.append({"path": entry, "size_bytes": len(data), "sha256": hashlib.sha256(data).hexdigest()})
    size, digest = measured(target)
    receipt = {"schema": 1, "derivation": "sorted-root-zip-stored-1980-unix0644-v1",
               "source": {"commit": pin["upstream"]["commit"], "patch_sha256": pin["oa_delta"]["sha256"],
                          "patched_tree": pin["oa_delta"]["expected_tree"]},
               "bundle": {"name": name, "size_bytes": size, "sha256": digest}, "files": files}
    (work / (name[:-4] + ".receipt.json")).write_text(json.dumps(receipt, sort_keys=True, separators=(",", ":")) + "\n", encoding="utf-8")
    return receipt


def main(argv=None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = parser.add_subparsers(dest="phase", required=True)
    m = sub.add_parser("materialize")
    m.add_argument("--sources", required=True, type=Path, help="the folder holding each pinned repository, bare, by its name")
    m.add_argument("--work", required=True, type=Path)
    m.add_argument("--git", required=True, type=Path)
    m.add_argument("--checkout", default=CHECKOUT, type=Path)
    b = sub.add_parser("build")
    if posix_native is None:
        b.add_argument("--work", required=True, type=Path)
        b.add_argument("--vcvars", required=True, type=Path)
        b.add_argument("--cmake", required=True, type=Path)
        b.add_argument("--vulkan-sdk", required=True, type=Path)
        b.set_defaults(platform="windows-x64")
    else:
        posix_native.add_build_arguments(b)
    z = sub.add_parser("bundle")
    z.add_argument("--work", required=True, type=Path)
    args = parser.parse_args(argv)
    pin = inputs()
    try:
        if args.phase == "materialize":
            materialize(args.sources.resolve(), args.work.resolve(), args.git, args.checkout.resolve(), pin)
        elif args.phase == "build":
            if args.platform == "windows-x64":
                tools = ((args.vcvars, args.cmake, args.vulkan_sdk) if posix_native is None
                         else posix_native.windows_tool_arguments(b, args))
                build(args.work.resolve(), pin, *tools)
            else:
                build_posix(args, pin)
        else:
            print(json.dumps(bundle(args.work.resolve(), pin)["bundle"]))
    except BUILD_REFUSALS as error:
        print("build_native: refused: %s" % error, file=sys.stderr)
        return 3
    return 0


if __name__ == "__main__":
    sys.exit(main())

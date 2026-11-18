"""sanitize.py OUT DEST: turn the state folders hist090_gen_windows_test.go.txt wrote into fixtures.

OUT holds one folder per history, each with the .hist090-places file the generator wrote:
the state folder, the test program, the account and the time of writing. Each folder is
copied to DEST/<history> with those replaced by {{STATE}}, {{SELF}}, {{SELFDIR}}, {{ACCOUNT}}
and {{SHARED}} (the account folder of the message history's programs), each program's file
key by {{KEY:<file>}} (a place program's, as programs/places.json keys it, by
{{KEY:places/<name>}}), each agent's enrollment binding by {{BINDING:<app>}}, lock files the runtime's own log and the place programs under programs/places left out, and history.json holding the time.
The Asks Book's record of the previous Book (asks/application.json) holds that file's
SHA-256 and size; where they are the file's as the runtime left it, they become
{{SHA256:asks/application.json}} and {{SIZE:asks/application.json}}, which the copy fills in
from the file at its new place.
A file whose name is longer than LONGEST_NAME characters is kept as long-<n> with its
extension in the same folder, and names.json maps that name to the one the runtime wrote:
a plain Git checkout on Windows stops at 260 characters.
"""
import hashlib
import json
import pathlib
import shutil
import sys

SKIP_DIRS = {"logging"}
LONGEST_NAME = 100


def escaped(s):
    return json.dumps(s)[1:-1]


def go_json(v):
    # encoding/json's form of an ApplicationDescriptor and its revision.
    return json.dumps(v, separators=(",", ":"), ensure_ascii=False).replace("<", "\\u003c").replace(">", "\\u003e").replace("&", "\\u0026")


def agent_bindings(src):
    """Each agent's enrollment binding: the SHA-256 of its descriptor and an empty revision, checked against the record."""
    path, descriptors = src / "applications" / "self-registered.json", src / "applications" / "descriptors.json"
    if not path.is_file() or not descriptors.is_file():
        return {}
    known = json.loads(descriptors.read_text())
    out = {}
    for name, entry in json.loads(path.read_text()).items():
        binding = (entry.get("agent") or {}).get("binding")
        if not binding:
            continue
        d = known[name]
        ordered = {k: d[k] for k in ("Name", "Program", "Title", "StartGuidance", "Activation")}
        computed = hashlib.sha256(go_json({"Descriptor": ordered, "Revision": ""}).encode()).hexdigest()
        if computed != binding:
            sys.exit(f"{name}: binding {binding} is not the descriptor's {computed}")
        out[binding] = "{{BINDING:" + name + "}}"
    return out


def mark_previous_book(src, rel, text):
    """A Book's record of the previous Book beside it, as marks for its new place; a record of another state stays."""
    previous = src / "asks" / "application.json"
    if rel.parts[0] != "asks" or rel.name == previous.name or not previous.is_file() or '"imported":{"sha256"' not in text:
        return text
    raw = previous.read_bytes()
    recorded = '"sha256":"%s","size":%d' % (hashlib.sha256(raw).hexdigest(), len(raw))
    if recorded not in text:
        print(f"{src.name}/{rel.as_posix()}: the record of the previous Book is not the file beside it; it stays as written")
        return text
    return text.replace(recorded, '"sha256":"{{SHA256:asks/application.json}}","size":{{SIZE:asks/application.json}}')


def mark_bindings(text, bindings):
    for value, mark in bindings.items():
        text = text.replace(value, mark)
    return text


def main(out, dest):
    out, dest = pathlib.Path(out), pathlib.Path(dest)
    for src in sorted(p for p in out.iterdir() if (p / ".hist090-places").is_file()):
        lines = (src / ".hist090-places").read_text().splitlines()
        state, self, account, written = lines[:4]
        shared = lines[4] if len(lines) > 4 else ""
        selfdir = self.rsplit("\\", 1)[0]
        pairs = []
        for value, mark in ((shared, "{{SHARED}}"), (state, "{{STATE}}"), (self, "{{SELF}}"), (selfdir, "{{SELFDIR}}"), (account, "{{ACCOUNT}}")):
            if not value:
                continue
            pairs += [(escaped(value), mark), (value, mark), (escaped(value.replace("\\", "/")), mark), (value.replace("\\", "/"), mark)]
        keys = src / "programs" / "keys.json"
        if keys.is_file():
            for exe, key in json.loads(keys.read_text()).items():
                pairs.insert(0, (key, "{{KEY:" + exe + "}}"))
        places = src / "programs" / "places.json"
        if places.is_file():
            for name, key in json.loads(places.read_text())["Keys"].items():
                pairs.insert(0, (key, "{{KEY:places/" + name + "}}"))
        bindings = agent_bindings(src)
        target = dest / src.name
        if target.exists():
            shutil.rmtree(target)
        names = {}
        for f in sorted(src.rglob("*")):
            rel = f.relative_to(src)
            if rel.parts[:2] == ("programs", "places"):
                continue
            if not f.is_file() or rel.parts[0] in SKIP_DIRS or f.name.endswith(".lock") or f.name == ".hist090-places" or f.name.startswith(".openabstractions-"):
                continue
            data = f.read_bytes()
            try:
                text = None if data.startswith(b"MZ") else data.decode("utf-8")
            except UnicodeDecodeError:
                text = None
            if text is not None:
                if rel.parts[0] == "applications":
                    text = mark_bindings(text, bindings)
                text = mark_previous_book(src, rel, text)
                for value, mark in pairs:
                    text = text.replace(value, mark)
                data = text.encode("utf-8")
            kept = rel
            if len(rel.name) > LONGEST_NAME:
                kept = rel.with_name("long-%d%s" % (len(names) + 1, rel.suffix))
                names[kept.as_posix()] = rel.as_posix()
            (target / kept).parent.mkdir(parents=True, exist_ok=True)
            (target / kept).write_bytes(data)
        if names:
            (target / "names.json").write_text(json.dumps(names, indent=1, sort_keys=True) + "\n")
        (target / "history.json").write_text(json.dumps({"written": written, "account": hashlib.sha256(account.encode()).hexdigest()}) + "\n")
        for f in target.rglob("*"):
            if f.is_file() and b"Users" in f.read_bytes():
                sys.exit(f"{f} still names a folder of this computer")


if __name__ == "__main__":
    main(*sys.argv[1:3])

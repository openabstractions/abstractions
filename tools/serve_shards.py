"""Windows shards of the serve package's tests, by measured time.

serve/testdata/windows-shards.tsv lists every top-level serve test with its
measured Windows seconds and its shard. `--write LOG` rebuilds it from a
`go test -v` log of the public Windows job: each test keeps its measured time,
a test the log does not time gets the log's mean, and the tests are placed
longest first on the shard with the least time so far. `--check` refuses a
file that misses a test of the package, names a test twice or names a test
the package no longer has. `--sync` adds the new tests and drops the ones that
are gone, and leaves every other row in its shard. The serve TestMain runs only the tests of shard
i when OA_TEST_SHARD is i/N.
"""
from __future__ import annotations

import argparse
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
TABLE = ROOT / "serve" / "testdata" / "windows-shards.tsv"
SHARDS = 3
TEST = re.compile(r"^func (Test\w+)\(t \*testing\.T\)", re.M)
TIMED = re.compile(r"--- (?:PASS|FAIL|SKIP): (Test\w+) \(([\d.]+)s\)")


def package_tests(root: Path = ROOT) -> list[str]:
    names: set[str] = set()
    for path in (root / "serve").glob("*_test.go"):
        names.update(TEST.findall(path.read_text(encoding="utf-8")))
    return sorted(names)


def read_table(path: Path = TABLE) -> list[tuple[str, float, int]]:
    rows = []
    for line in path.read_text(encoding="utf-8").splitlines():
        if not line or line.startswith("#"):
            continue
        name, seconds, shard = line.split("\t")
        rows.append((name, float(seconds), int(shard)))
    return rows


def place(times: dict[str, float], shards: int = SHARDS) -> dict[str, int]:
    load = [0.0] * shards
    placed = {}
    for name in sorted(times, key=lambda n: (-times[n], n)):
        shard = min(range(shards), key=lambda i: (load[i], i))
        placed[name] = shard + 1
        load[shard] += times[name]
    return placed


def write(log: Path, root: Path = ROOT) -> None:
    tests = package_tests(root)
    measured = {}
    for line in log.read_text(encoding="utf-8", errors="replace").splitlines():
        m = TIMED.search(line)
        if m and m.group(1) in tests:
            measured[m.group(1)] = float(m.group(2))
    mean = sum(measured.values()) / max(len(measured), 1)
    times = {name: measured.get(name, round(mean, 2)) for name in tests}
    placed = place(times)
    lines = ["# serve test\tWindows seconds (measured, or the log's mean)\tshard of %d; scripts/serve_shards.py --write rebuilds it" % SHARDS]
    lines += [f"{name}\t{times[name]:.2f}\t{placed[name]}" for name in tests]
    (root / "serve" / "testdata" / "windows-shards.tsv").write_text("\n".join(lines) + "\n", encoding="utf-8", newline="\n")


def sync(root: Path = ROOT) -> tuple[list[str], list[str]]:
    """Give each new test the mean time and the shard with the least time, drop each test that is gone."""
    path = root / "serve" / "testdata" / "windows-shards.tsv"
    head = [line for line in path.read_text(encoding="utf-8").splitlines() if line.startswith("#")]
    tests = set(package_tests(root))
    rows = {name: (seconds, shard) for name, seconds, shard in read_table(path)}
    gone, new = sorted(set(rows) - tests), sorted(tests - set(rows))
    mean = round(sum(seconds for seconds, _ in rows.values()) / max(len(rows), 1), 2)
    for name in gone:
        del rows[name]
    load = [0.0] * SHARDS
    for seconds, shard in rows.values():
        load[shard - 1] += seconds
    for name in new:
        shard = min(range(SHARDS), key=lambda i: (load[i], i))
        rows[name] = (mean, shard + 1)
        load[shard] += mean
    lines = head + [f"{name}\t{rows[name][0]:.2f}\t{rows[name][1]}" for name in sorted(rows)]
    path.write_text("\n".join(lines) + "\n", encoding="utf-8", newline="\n")
    return new, gone


def findings(root: Path = ROOT) -> list[str]:
    rows = read_table(root / "serve" / "testdata" / "windows-shards.tsv")
    found, seen = [], set()
    for name, _, shard in rows:
        if name in seen:
            found.append(f"{name} is in more than one shard")
        seen.add(name)
        if not 1 <= shard <= SHARDS:
            found.append(f"{name} has shard {shard}, outside 1..{SHARDS}")
    tests = set(package_tests(root))
    found += [f"{name} is in no shard; run scripts/serve_shards.py --sync" for name in sorted(tests - seen)]
    found += [f"{name} is no longer a serve test" for name in sorted(seen - tests)]
    return found


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--write", type=Path)
    parser.add_argument("--sync", action="store_true", help="add the new tests and drop the ones that are gone")
    parser.add_argument("--check", action="store_true")
    args = parser.parse_args()
    if args.write:
        write(args.write)
    if args.sync:
        new, gone = sync()
        print(f"serve shards: {len(new)} new, {len(gone)} gone")
    if args.check or not (args.write or args.sync):
        found = findings()
        for line in found:
            print(line)
        if found:
            return 1
        loads = [0.0] * SHARDS
        for _, seconds, shard in read_table():
            loads[shard - 1] += seconds
        print("serve shards: every test in exactly one shard; Windows seconds per shard " + ", ".join(f"{s:.0f}" for s in loads))
    return 0


if __name__ == "__main__":
    sys.exit(main())

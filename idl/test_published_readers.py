"""A reader built from the last published inference definition reads today's journal pages.

The pages come from TestRequestsCarryTheReportedPrice
(abstraction-inference/go/service), which writes the Audit and Requests pages
of a priced hosted call, an unpriced hosted call and a local call, and from
TestRequestsNameTheEngineAndTheHostReason, which writes the Requests page of
entries that name their engine and the paired host's reason. The Python
and JavaScript codecs here are generated from inference.thrift as published.tsv
names it, so an app built with that SDK reads the same pages.
"""
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

import compat_published
from personfolders import setUpModule, tearDownModule  # noqa: F401  (processes inherit the redirected folders)

ROOT = compat_published.ROOT
DEFINITION = 'openabstractions-flat/abstraction-inference/inference.thrift'
PAGES = ROOT/'openabstractions-flat/abstraction-inference/go/service/testdata/priced-pages.json'


def generate(gen, revision, scratch):
    """Write the Python and JavaScript codecs of inference.thrift at revision, and of what it includes, under scratch/out."""
    source = compat_published.projection(ROOT, revision, scratch)
    if not compat_published.materialize(ROOT, revision, DEFINITION, scratch, source_for=source):
        raise AssertionError(f'{DEFINITION} is absent at {revision[:12]}')
    definition = scratch/DEFINITION
    imports = []
    for included in sorted(scratch.glob('openabstractions-flat/*/*.thrift')):
        if included == definition:
            continue
        alone = scratch/'included'/included.stem
        for language in ('python', 'javascript'):
            subprocess.run([str(gen), str(included), str(alone), language], cwd=ROOT/'idl'/'gen', check=True, capture_output=True)
        for index in alone.glob('js/**/index.mjs'):
            imports.append(f'--js-import={included.stem}=../../../{index.parent.relative_to(alone/"js").as_posix()}/index.mjs')
        shutil.copytree(alone, scratch/'out', dirs_exist_ok=True)
    for language, extra in (('python', []), ('javascript', [*imports, '--resolve'])):
        subprocess.run([str(gen), str(definition), str(scratch/'out'), language, *extra],
                       cwd=ROOT/'idl'/'gen', check=True, capture_output=True)
    return 'struct RequestPage' in definition.read_text(encoding='utf-8')


class PublishedReaders(unittest.TestCase):
    def test_090_reader_reads_priced_pages(self):
        pages = json.loads(PAGES.read_bytes())
        page = {name: json.dumps(value, separators=(',', ':')) for name, value in pages.items()}
        revisions = [r for repository, r in compat_published.published_baselines(ROOT) if repository == 'abstraction-inference']
        self.assertTrue(revisions)
        with tempfile.TemporaryDirectory(prefix='oa-published-readers-') as top:
            gen = Path(top)/'gen.exe'
            subprocess.run(['go', '-C', str(ROOT/'idl'/'gen'), 'build', '-o', str(gen), '.'],
                           env={**os.environ, 'GOWORK': 'off'}, check=True, capture_output=True)
            for revision in revisions:
                with self.subTest(revision=revision[:12]):
                    scratch = Path(top)/revision[:12]
                    requests = generate(gen, revision, scratch)
                    names = [n for n in sorted(page) if n == 'audit' or requests]
                    kinds = ['AuditPage' if n == 'audit' else 'RequestPage' for n in names]
                    counts = [str(len(pages[n]['entries'])) for n in names]
                    py = scratch/'out'/'py'
                    script = ("import importlib, sys\n"
                              "sys.path.insert(0, sys.argv[1])\n"
                              "m = importlib.import_module('abstraction.inference.api._codec')\n"
                              "for kind, data in zip(sys.argv[2::2], sys.argv[3::2]):\n"
                              "    print(kind, len(m.from_json(getattr(m, kind), data.encode()).entries))\n")
                    args = [a for kind, n in zip(kinds, names) for a in (kind, page[n])]
                    done = subprocess.run([sys.executable, '-I', '-c', script,
                                           str(py), *args],
                                          capture_output=True, text=True)
                    self.assertEqual(done.returncode, 0, done.stderr)
                    self.assertEqual(done.stdout.split(), [w for kind, c in zip(kinds, counts) for w in (kind, c)])
                    internal = (scratch/'out'/'js'/'abstraction'/'inference'/'api'/'internal.mjs').as_uri()
                    script = ("const m = await import(process.argv[1]);"
                              "const enc = new TextEncoder();"
                              "for (let i = 2; i < process.argv.length; i += 2)"
                              " console.log(process.argv[i], m.fromJson(process.argv[i], enc.encode(process.argv[i + 1])).entries.length);")
                    done = subprocess.run(['node', '--input-type=module', '-e', script, internal, *args],
                                          capture_output=True, text=True)
                    self.assertEqual(done.returncode, 0, done.stderr)
                    self.assertEqual(done.stdout.split(), [w for kind, c in zip(kinds, counts) for w in (kind, c)])


if __name__ == '__main__':
    unittest.main()

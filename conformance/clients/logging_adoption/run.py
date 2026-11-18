"""Run the logging adoption fixture: one-line adoption and crash reports in five languages.

Builds each language's program (go/, python/, javascript/, rust/, cpp/), writes
the plan and runs adoption_test.go, which serves a runtime and checks each
program's first record and crash record in the store's memory rings
(designs/0.9.0/logging.md L2 and L5, logging CONTRACT.md LOG-S17 and LOG-S18).
No product is installed and no installed runtime is reached.

The C++ program builds with MSVC: run from a vcvars64 developer environment,
or let cpp/build.py take one. No arguments shows help.
"""
import argparse
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent))
from workspace import environment, dry_run_stop, DRY_RUN_HELP  # noqa: E402

ROOT = HERE.parents[2]
BUILD = ROOT / '.build' / 'logging-adoption'
LANGUAGES = ['go', 'python', 'javascript', 'rust', 'cpp']

parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
parser.add_argument('--language', action='append', choices=LANGUAGES, help='a language to run; repeat for several (default: all)')
parser.add_argument('--dry-run', action='store_true', help=DRY_RUN_HELP)
if len(sys.argv) == 1:
    parser.print_help()
    raise SystemExit(0)
args = parser.parse_args()
if args.dry_run:
    dry_run_stop('logging_adoption', args)
languages = args.language or LANGUAGES
BUILD.mkdir(parents=True, exist_ok=True)
env = environment(BUILD)


def language_module(name):
    spec = importlib.util.spec_from_file_location('adopt_' + name, HERE / name / 'build.py')
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


plan = {}
for language in languages:
    work = BUILD / language
    work.mkdir(parents=True, exist_ok=True)
    if language == 'go':
        program = work / ('adopt-go.exe' if os.name == 'nt' else 'adopt-go')
        subprocess.run(['go', 'build', '-buildvcs=false', '-o', str(program), 'main.go'], cwd=HERE / 'go', env=env, check=True)
        plan[language] = {'argv': [str(program)], 'env': {}, 'stack': True}
        continue
    module = language_module(language)
    language_env = module.env(dict(env))
    argv = module.build(work, language_env)
    extra = {k: v for k, v in language_env.items() if env.get(k) != v}
    plan[language] = {'argv': [str(a) for a in argv], 'env': extra, 'stack': True}
    print('built', language, file=sys.stderr)

plan_path = BUILD / 'plan.json'
plan_path.write_text(json.dumps(plan, indent=2), encoding='utf-8')
result = subprocess.run(['go', 'test', '-count=1', '-v', '-timeout', '15m', 'adoption_test.go'], cwd=HERE,
                        env=dict(env, OA_ADOPT_PLAN=str(plan_path)))
raise SystemExit(result.returncode)

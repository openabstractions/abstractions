"""Run a Go logging host and prove independent clients reach its service-owned file.

No arguments shows help. Builds use .build/logging-service-proof; each run uses
a fresh private output directory and isolated client home. No product is installed.
"""
import argparse
import gzip
import json
import os
from pathlib import Path
import queue
import re
import shutil
import subprocess
import sys
import threading
import time
import uuid

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent))
from workspace import environment, layer, msvc_toolchain, certify_msvc, msvc_ninja_arguments, source_revision, dry_run_stop, DRY_RUN_HELP, CMAKE_BUILD_TYPE_RELEASE, ReadinessOutput
ROOT = HERE.parents[2]
BUILD = ROOT / '.build' / 'logging-service-proof'

parser = argparse.ArgumentParser(description=__doc__ + '\nThe C++ client certifies MSVC on Windows: run from a '
                                 'vcvars64 developer environment; other toolchains are refused before building.')
parser.add_argument('--language', choices=['go', 'cpp', 'all'], default='all')
parser.add_argument('--dry-run', action='store_true', help=DRY_RUN_HELP)
parser.add_argument('--toolchain', action='store_true', help='print CMake version without running tests')
if len(sys.argv) == 1:
    parser.print_help()
    raise SystemExit(0)
args = parser.parse_args()
if args.toolchain:
    cmake = msvc_toolchain(dict(os.environ))
    generator = msvc_ninja_arguments(cmake)
    subprocess.run([cmake, '--version'], check=True)
    subprocess.run([generator[-1].split('=', 1)[1], '--version'], check=True)
    raise SystemExit(0)
source_revision()
if args.dry_run: dry_run_stop('logging', args)
if os.name != 'nt':
    raise SystemExit('This service proof currently measures Windows only.')
BUILD.mkdir(parents=True, exist_ok=True)
env = environment(BUILD)
cmake = msvc_toolchain(env) if args.language in ('cpp', 'all') else None

def run(command, cwd=ROOT, environment=env, timeout=120, echo=True):
    result = subprocess.run(list(map(str, command)), cwd=cwd, env=environment,
                            capture_output=True, text=True, encoding='utf-8', timeout=timeout)
    if echo:
        print(result.stdout.replace(str(ROOT), '$ROOT').replace(ROOT.as_posix(), '$ROOT'), end='')
    if result.returncode:
        raise RuntimeError(result.stdout + result.stderr)
    return result.stdout

run(['go', 'version'])
host = BUILD / ('host-' + uuid.uuid4().hex[:12]) / 'host.exe'
host.parent.mkdir()  # selected artifact has an empty, fixture-owned sibling roster
run(['go', 'build', '-buildvcs=false', '-o', host, './serve'])
languages = ['go', 'cpp'] if args.language == 'all' else [args.language]
clients = {}
if 'go' in languages:
    dependencies = run(['go', 'list', '-deps', HERE / 'client.go'], echo=False)
    for forbidden in ['github.com/openabstractions/abstraction-logging/go',
                      'github.com/openabstractions/abstraction-job/go',
                      'github.com/openabstractions/abstraction-download/go']:
        if forbidden in dependencies.splitlines():
            raise RuntimeError('client imports provider: ' + forbidden)
    run(['go', 'build', '-buildvcs=false', '-o', BUILD / 'go-client.exe', HERE / 'client.go'])
    clients['go'] = BUILD / 'go-client.exe'
if 'cpp' in languages:
    # Short, fresh trees per run: a cache configured by another toolchain
    # installs no per-configuration export file, and the consumer's object
    # paths must stay under the Windows path limit.
    identity = uuid.uuid4().hex[:8]
    native = BUILD / ('n-' + identity)
    stage = BUILD / ('s-' + identity)
    consumer = BUILD / ('c-' + identity)
    generator = msvc_ninja_arguments(cmake)
    run([cmake, '-S', layer('abstraction-logging') / 'cpp',
         '-B', native, *generator, '-DBUILD_SHARED_LIBS=OFF',
         '-DCMAKE_DISABLE_FIND_PACKAGE_abstraction_ipc=TRUE',
         '-DABSTRACTION_LOGGING_BUILD_TESTS=ON', CMAKE_BUILD_TYPE_RELEASE])
    certify_msvc(native)
    run([cmake, '--build', native, '--config', 'Release', '--parallel', '2'])
    # The package's own reader tests, built by the certified MSVC toolchain.
    ctest = Path(cmake).with_name('ctest.exe')
    tests = run([ctest, '--test-dir', native, '-C', 'Release', '--output-on-failure', '--no-tests=error'])
    if 'logging_attestation_fields' not in tests or '100% tests passed' not in tests:
        raise RuntimeError('C++ logging reader tests did not all run and pass')
    print('PASS: C++ logging package tests under the certified MSVC toolchain')
    run([cmake, '--install', native, '--config', 'Release', '--prefix', stage])
    run([cmake, '-S', HERE, '-B', consumer, *generator, '-DCMAKE_PREFIX_PATH=' + str(stage), CMAKE_BUILD_TYPE_RELEASE])
    certify_msvc(consumer)
    run([cmake, '--build', consumer, '--config', 'Release', '--parallel', '2'])
    clients['cpp'] = consumer / 'logging_consumer.exe'

def stored_lines(output):
    # The runtime's tiered store keeps history as gzip segments named by
    # their position in the history folder; an earlier store kept plain files.
    history = output.with_name(output.name + '.history')
    files = sorted(history.glob('*.jsonl*')) if history.is_dir() else []
    if output.is_file():
        files.append(output)
    for path in files:
        data = path.read_bytes()
        if path.suffix == '.gz':
            data = gzip.decompress(data) if data else b''
        yield from (line for line in data.decode('utf-8').splitlines() if line.strip())


def fixture_records(output):
    records = [json.loads(line) for line in stored_lines(output)]
    # Generated-output retention writes directly to the runtime's own sink.
    # IPC writes carry the receiver's identity hop even if a client reuses
    # the lifecycle event name. Keep every other row in the proof.
    return [record for record in records if not (
        record.get('msg') == 'abstraction.storage/retention.pass'
        and 'identity' not in record
        and record.get('attrs', {}).get('class') == 'tmp'
        and record.get('attrs', {}).get('kind') == 'generated-output'
    )]


def settled_records(output, count=None, seconds=5.0):
    # Application records reach the disk in batches, at most a second apart.
    deadline = time.monotonic() + seconds
    while True:
        records = fixture_records(output)
        if count is not None and len(records) >= count or time.monotonic() > deadline:
            return records
        time.sleep(0.1)


for language, executable in clients.items():
    case = BUILD / uuid.uuid4().hex
    client_home = case / 'client-home'
    client_home.mkdir(parents=True)
    output = case / 'service' / 'records.jsonl'
    endpoint = '\\\\.\\pipe\\oa-logging-proof-' + uuid.uuid4().hex
    client_env = dict(env, ABSTRACTION_LOG_ENDPOINT=endpoint)
    for variable in ['HOME', 'USERPROFILE', 'LOCALAPPDATA', 'APPDATA', 'XDG_CONFIG_HOME',
                     'XDG_DATA_HOME', 'XDG_STATE_HOME', 'XDG_CACHE_HOME']:
        client_env[variable] = str(client_home)
    server = subprocess.Popen([str(host), 'serve', 'runtime',
                               '--isolated', 'logging-' + uuid.uuid4().hex[:12],
                               '--state-dir', str((case / 'service').resolve()),
                               '--log-endpoint', endpoint, '--out', str(output.resolve()),
                               '--without-jobs', '--without-models', '--supervised',
                               # The proof's record is INFO; the default keeps WARN and above.
                               '--log-keep', 'info'],
                              env=env, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                              text=True, encoding='utf-8')
    ready = ReadinessOutput(server)
    try:
        ready.expect('READY 1')
        run([executable, 'write'], cwd=client_home, environment=client_env, timeout=15)
        # The client process is gone; the service and its record remain.
        if server.poll() is not None:
            raise RuntimeError('service died with its client')
        records = settled_records(output, 1)
        if len(records) != 1:
            raise RuntimeError('wrong record count')
        record = records[0]
        assert record['schema'] == 1 and record['level'] == 0
        assert record['msg'] == 'from ' + language + '\nsecond line ☃'
        assert record['attrs'] == {'language': language, 'empty': ''}
        peer = record['identity'][-1]
        assert len(record['identity']) == 2 and peer['hop'] == 1
        assert record['identity'][0]['by'] == 'self' and not record['identity'][0]['verified']
        assert peer['verified'] and peer['by'] == 'identity/windows'
        assert peer['user'] and Path(peer['exe']).resolve() == executable.resolve()
        before = records
        run([executable, 'bad-schema'], cwd=client_home, environment=client_env, timeout=15)
        assert settled_records(output, seconds=2.0) == before, 'invalid record reached provider'
        assert not list(client_home.rglob('*')), 'client created local state'
    finally:
        ready.finish()
    run([executable, 'absent'], cwd=client_home, environment=client_env, timeout=15)
    assert not list(client_home.rglob('*')), 'absent-service fallback created state'
    assert settled_records(output, seconds=0.0) == before, 'absent client changed service storage'
    print('PASS:', language, 'independent client -> generated protocol -> shared IPC -> identity-bound Go service -> provider')
    print('PASS: client exited; record survived; schema refused; absent service errored; no client store')

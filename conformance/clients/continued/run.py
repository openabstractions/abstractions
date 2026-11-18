"""Prove requests past one frame (abstraction-ipc IPC-S13) from the C library, Node and Bun against Go's receiver.

Builds the shared C library (for the C client and Bun), the static library with
the Node addon, the C client probe/main.c, and Go's receiver fixture
abstraction-identity/listen/testdata/partsecho, then runs every case for each
client: one frame, one frame and one byte, three frames, 64 MiB with flat
memory, two calls side by side on one connection, a cancel between two parts,
and a receiver without the bit (0.9.0's bytes). Windows (MSVC from a vcvars64
developer environment) and Linux.
Bun runs only with --bun; without it Bun stays unproven on this host.
"""
import argparse, hashlib, importlib.util, json, os, queue, subprocess, sys, threading
from pathlib import Path
ROOT = Path(__file__).resolve().parents[3]
HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent))
from workspace import cmake_for, certify_compiler, build_root, build_tree, KEEP_HELP, resolved_executable, CMAKE_BUILD_TYPE_RELEASE
_spec = importlib.util.spec_from_file_location('js_services_run', HERE.parent / 'js_services' / 'run.py')
js_services = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(js_services)
WINDOWS = os.name == 'nt'
FRAME = 1 << 20
TOO_LARGE, CANCELLED, INVALID = 11, 7, 4
STEPS = None  # the C client, which also runs the stepwise cases
# A copy of a 64 MiB request would raise the peak by 64 MiB; the clients stay
# far below this.
FLAT = 16 << 20


def request(spec):
    """The bytes a client sends for a spec: byte i is i % 251, 'h' first when held."""
    held = spec.startswith('h:')
    length = int(spec[2:] if spec[:2] in ('h:', 's:') else spec)
    data = (bytearray(range(251)) * (length // 251 + 1))[:length]
    if held and data:
        data[0] = 0x68
    return bytes(data)


def answer(spec):
    data = request(spec)
    return f'{len(data)} {hashlib.sha256(data).hexdigest()}'


class Receiver:
    """partsecho on its own endpoint; lines it prints arrive on a queue."""
    def __init__(self, program, endpoint, parts=True):
        self.process = subprocess.Popen([str(program), endpoint] + ([] if parts else ['--no-parts']),
            stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)
        self.lines = queue.Queue()
        threading.Thread(target=self._read, daemon=True).start()
        self.expect('ready')

    def _read(self):
        for line in self.process.stdout:
            self.lines.put(line.strip())
        self.lines.put(None)

    def expect(self, word, timeout=60):
        while True:
            line = self.lines.get(timeout=timeout)
            if line is None:
                raise RuntimeError(f'receiver ended before {word!r}')
            if line == word:
                return
            if line == 'whole':
                raise RuntimeError('the receiver took a cancelled request whole')

    def say(self, line):
        self.process.stdin.write(line + '\n')
        self.process.stdin.flush()

    def connections(self):
        self.process.stdin.close()
        line = self.lines.get(timeout=60)
        self.process.wait(timeout=60)
        return int(line)


def client_run(client, endpoint, specs, receiver=None):
    """Runs one client invocation; for a held call, cancels it once the receiver holds it."""
    process = subprocess.Popen(client + [endpoint] + specs, stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)
    if any(s.startswith('h:') for s in specs):
        receiver.expect('held')
        process.stdin.write('\n')
        process.stdin.flush()
    out, _ = process.communicate(timeout=120)
    if process.returncode:
        raise RuntimeError(f'{client[0]} exited {process.returncode}: {out}')
    if out.lstrip().startswith('{'):
        report = json.loads(out)
        return [(r['status'], r['sent'], r['reply']) for r in report['results']], report['growth']
    lines = out.strip().splitlines()
    calls = []
    for line in lines[:-1]:
        status, sent, *reply = line.split(' ', 2)
        calls.append((int(status), int(sent), reply[0] if reply else ''))
    return calls, int(lines[-1].split()[1])


def prove(name, client, program, endpoint_root):
    def endpoint(case):
        return (r'\\.\pipe\oa-continued-' + f'{os.getpid()}-{name}-{case}') if WINDOWS else str(endpoint_root / f'{name}-{case}.sock')

    def check(case, specs, want_status=0, parts=True, connections=None, flat=False):
        e = endpoint(case)
        receiver = Receiver(program, e, parts)
        try:
            calls, growth = client_run(client, e, specs, receiver)
            for spec, (status, sent, reply) in zip(specs, calls):
                held = spec.startswith('h:')
                want = CANCELLED if held else want_status
                if status != want or (want == 0 and reply != answer(spec)):
                    raise RuntimeError(f'{name} {case}: {spec} gave status {status}, reply {reply!r}')
                if status == TOO_LARGE and sent != 0:
                    raise RuntimeError(f'{name} {case}: a refused request reports {sent} bytes sent')
            if any(s.startswith('h:') for s in specs):
                # The handler reads on after the client's cancel; its read fails.
                receiver.say('resume')
                receiver.expect('cancelled')
            if flat and growth > FLAT:
                raise RuntimeError(f'{name} {case}: peak memory rose {growth} bytes for a 64 MiB request')
        finally:
            count = receiver.connections()
        if connections is not None and count != connections:
            raise RuntimeError(f'{name} {case}: {count} connections, want {connections}')
        print(f'PASS {name} {case}: {", ".join(specs)}; peak growth {growth >> 10} KiB, {count} connections', flush=True)

    if name == 'c':
        steps(program, endpoint)
    check('one-frame', [str(FRAME)])
    check('one-frame-and-one-byte', [str(FRAME + 1)])
    check('three-frames', [str(3 * FRAME)])
    check('64MiB', [str(64 * FRAME)], flat=True)
    check('side-by-side', [str(3 * FRAME), str(3 * FRAME + 5), '100'], connections=1)
    check('many-at-once', [str(3 * FRAME + i) for i in range(8)] + [str(100 + i) for i in range(16)], connections=1)
    check('sessions-off', ['s:' + str(FRAME + 1)])
    check('cancel-between-parts', ['h:' + str(64 * FRAME)])
    check('receiver-without-the-bit', [str(FRAME + 1)], want_status=TOO_LARGE, parts=False)
    check('receiver-without-the-bit-one-frame', [str(FRAME)], parts=False)


def steps(program, endpoint):
    """The stepwise calls through the C client: release after an early answer,
    a step after the end, and two steps of one call at once."""
    def run(case, mode, hold=False):
        e = endpoint(case)
        receiver = Receiver(program, e)
        try:
            out = subprocess.run([str(STEPS), e, mode], capture_output=True, text=True, timeout=300)
            if out.returncode:
                raise RuntimeError(f'c {case}: exited {out.returncode}: {out.stdout} {out.stderr}')
            if hold:
                receiver.expect('held')
                receiver.say('resume')
                receiver.expect('cancelled')
            return out.stdout.split(), receiver
        finally:
            count = receiver.connections()
            print(f'      {case}: {count} connections', flush=True)
            if case == 'release-after-an-early-answer' and count != 1:
                raise RuntimeError(f'c {case}: {count} connections, want 1: released calls ended the channel')
    words, _ = run('release-after-an-early-answer', 'early')
    if words[:3] != ['early', '70', '0'] or words[3:] != answer('100').split():
        raise RuntimeError(f'c release after an early answer: {words}')
    print('PASS c release-after-an-early-answer: 70 calls answered early and released; one more call answered', flush=True)
    words, _ = run('step-after-the-end', 'after-end')
    if words != ['after-end', '0', '0', str(INVALID), str(INVALID)]:
        raise RuntimeError(f'c step after the end: {words}')
    print('PASS c step-after-the-end: a part and an end after the end are INVALID_ARGUMENT', flush=True)
    words, _ = run('two-steps-at-once', 'two', hold=True)
    if words[0] != 'two' or sorted(words[1:]) != sorted([str(INVALID), str(CANCELLED)]):
        raise RuntimeError(f'c two steps at once: {words}')
    print('PASS c two-steps-at-once: one is INVALID_ARGUMENT, the other ends at the cancel', flush=True)


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument('--run', action='store_true', help='build and run every case')
    p.add_argument('--cmake', help='CMake executable (Windows: Visual Studio\'s, from a vcvars64 environment)')
    p.add_argument('--node', default='node', help='Node.js executable (default: node on PATH)')
    p.add_argument('--node-sdk', type=Path, default=js_services.DEFAULT_SDK, help='node-gyp devdir, as js_services/run.py takes it')
    p.add_argument('--bun', help='Bun executable; without it Bun is not run')
    p.add_argument('--source', type=Path, default=ROOT / 'openabstractions-flat/abstraction-identity',
                   help='the abstraction-identity module partsecho is built from (default: this checkout\'s)')
    p.add_argument('--keep', metavar='DIR', help=KEEP_HELP)
    a = p.parse_args()
    if not a.run:
        p.print_help()
        return
    env = dict(os.environ)
    cmake = cmake_for(env, a.cmake)
    node = resolved_executable(a.node)
    version = subprocess.check_output([node, '--version'], text=True).strip()

    def run(args, cwd=ROOT, extra=None):
        subprocess.run(list(map(str, args)), cwd=cwd, env={**env, **(extra or {})}, check=True, timeout=1200)

    with build_tree('cont-', a.keep, build_root() if WINDOWS else None, ignore_cleanup_errors=True) as b:
        ipc = ROOT / 'openabstractions-flat/abstraction-identity/cpp'
        release = [CMAKE_BUILD_TYPE_RELEASE]
        for kind, shared in (('shared', 'ON'), ('static', 'OFF')):
            run([cmake, '-S', ipc, '-B', b / kind, '-DBUILD_SHARED_LIBS=' + shared, '-DABSTRACTION_IPC_BUILD_TESTS=OFF',
                 '-DCMAKE_INSTALL_PREFIX=' + str(b / (kind + '-prefix')), *release])
            certify_compiler(b / kind)
            run([cmake, '--build', b / kind, '--config', 'Release'])
            run([cmake, '--install', b / kind, '--config', 'Release'])
        run([cmake, '-S', HERE / 'probe', '-B', b / 'probe', '-DCMAKE_PREFIX_PATH=' + str(b / 'shared-prefix'), *release])
        run([cmake, '--build', b / 'probe', '--config', 'Release'])
        probe = next(p for p in (b / 'probe').rglob('continued_probe' + ('.exe' if WINDOWS else '')) if p.is_file())
        global STEPS
        STEPS = probe
        npm_env = dict(env, NPM_CONFIG_CACHE=str(b / 'npm-cache'))
        headers, library = js_services.node_sdk(node, npm_env, a.node_sdk.resolve(), version)
        addon_source = ROOT / 'openabstractions-flat/abstraction-identity/javascript'
        run([cmake, '-S', addon_source, '-B', b / 'addon', '-DCMAKE_PREFIX_PATH=' + str(b / 'static-prefix'),
             '-DNODE_INCLUDE_DIR=' + str(headers), *(['-DNODE_IMPORT_LIBRARY=' + str(library)] if library else []), *release])
        run([cmake, '--build', b / 'addon', '--config', 'Release'])
        addon = next(p for p in (b / 'addon').rglob('oa_ipc_node.node') if p.is_file())
        partsecho = b / ('partsecho' + ('.exe' if WINDOWS else ''))
        run(['go', 'build', '-o', partsecho, './listen/testdata/partsecho'], cwd=a.source.resolve())
        shared_library = next(p for p in (b / 'shared-prefix').rglob('abstraction_ipc.dll' if WINDOWS else 'libabstraction_ipc.so') if p.is_file())
        clients = [('c', [str(probe)]), ('node', [str(node), str(HERE / 'continued.mjs'), 'node', str(addon)])]
        if a.bun:
            clients.append(('bun', [str(resolved_executable(a.bun)), str(HERE / 'continued.mjs'), 'bun', str(shared_library)]))
        for name, client in clients:
            prove(name, client, partsecho, b)
        if not a.bun:
            print('NOT PROVEN bun: pass --bun <executable>', flush=True)


if __name__ == '__main__':
    main()

// The JavaScript client of the continued-request cases (IPC-S13), through the
// shared transport's exchangeFrame: the Node addon (kind node) or the Bun FFI
// binding (kind bun). Arguments: kind, the native binding (the addon, or the
// shared library for Bun), the endpoint, then one request per call as the C
// probe takes them, all placed at once. A held call is cancelled when a line
// arrives on standard input. Output: one JSON line with each call's
// {status, sent, reply} and the growth of the peak resident memory during the
// calls.
import {createRequire} from 'node:module';
import {createInterface} from 'node:readline';

const [kind, binding, endpoint, ...specs] = process.argv.slice(2);
let Transport;
if (kind === 'bun') {
  if (!globalThis.Bun) throw new Error('the selected executable must be Bun');
  process.env.ABSTRACTION_IPC_LIBRARY = binding;
  ({BunFrameTransport: Transport} = await import('../../../openabstractions-flat/abstraction-identity/javascript/bun.js'));
} else {
  if (kind !== 'node' || globalThis.Bun) throw new Error('the selected executable must be Node');
  if (!(createRequire(import.meta.url)(binding).features() & 128)) throw new Error('the addon must carry continued requests');
  process.env.ABSTRACTION_IPC_NODE = binding;
  ({FrameTransport: Transport} = await import('../../../openabstractions-flat/abstraction-identity/javascript/index.js'));
}

const calls = specs.map((spec) => {
  const held = spec.startsWith('h:'), sessions = !spec.startsWith('s:');
  const frame = new Uint8Array(Number(held || !sessions ? spec.slice(2) : spec));
  for (let i = 0; i < frame.length; i++) frame[i] = i % 251;
  if (held && frame.length) frame[0] = 0x68;
  return {frame, sessions, cancel: held ? new AbortController() : null};
});
const lines = createInterface({input: process.stdin});
lines.on('line', () => { for (const call of calls) call.cancel?.abort(); });
const peak = () => process.resourceUsage().maxRSS * 1024;
const before = peak();
const results = await Promise.all(calls.map(async ({frame, sessions, cancel}) => {
  const transport = new Transport(endpoint, {timeout: 60000, sessions, cancellation: cancel?.signal ?? null});
  try {
    const reply = await transport.exchangeFrame(frame);
    return {status: 0, sent: frame.length, reply: new TextDecoder().decode(reply)};
  } catch (error) {
    if (typeof error.status !== 'number') throw error;
    return {status: error.status, sent: error.transferred ?? 0, code: error.code ?? '', reply: ''};
  }
}));
const growth = Math.max(0, peak() - before);
console.log(JSON.stringify({runtime: kind, results, growth}));
lines.close();
process.exit(0);

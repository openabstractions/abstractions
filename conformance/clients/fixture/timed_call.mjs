import assert from 'node:assert/strict';
import {createRequire} from 'node:module';
import {ResolverClient} from '../../../openabstractions-flat/abstraction-facade/javascript/js/abstraction/facade/index.mjs';

const [kind, binding, endpoint, sessions, maxFrame, timeout] = process.argv.slice(2);
const timedFeature = 16;
let Transport, version, features;
if (kind === 'bun') {
  version = globalThis.Bun?.version;
  assert.ok(version, 'the selected executable must be Bun');
  const {dlopen} = await import('bun:ffi');
  const library = dlopen(binding, {
    oa_ipc_version: {args: [], returns: 'u32'},
    oa_ipc_features: {args: [], returns: 'u32'},
    oa_ipc_session_call_timed: {
      args: ['ptr', 'u64', 'u32', 'ptr', 'ptr', 'ptr', 'u64', 'u32', 'u32', 'function', 'ptr', 'ptr', 'ptr'],
      returns: 'i32',
    },
  });
  try {
    assert.equal(library.symbols.oa_ipc_version(), 1);
    features = library.symbols.oa_ipc_features();
  } finally {
    library.close();
  }
  process.env.ABSTRACTION_IPC_LIBRARY = binding;
  ({BunFrameTransport: Transport} = await import('../../../openabstractions-flat/abstraction-identity/javascript/bun.js'));
} else {
  assert.equal(kind, 'node');
  assert.equal(globalThis.Bun, undefined, 'the selected executable must be Node');
  version = process.versions.node;
  assert.ok(version);
  const addon = createRequire(import.meta.url)(binding);
  assert.equal(typeof addon.callTimed, 'function');
  features = addon.features();
  process.env.ABSTRACTION_IPC_NODE = binding;
  ({FrameTransport: Transport} = await import('../../../openabstractions-flat/abstraction-identity/javascript/index.js'));
}
assert.ok(features & timedFeature, 'the selected native IPC build must advertise timed call');

const client = new ResolverClient(new Transport(endpoint, {
  timeout: Number(timeout), maxFrame: Number(maxFrame), sessions: sessions === 'true',
}));
const resolution = await client.resolve({
  capability: 'fixture.timed-call', scope: 'local', contracts: ['fixture/timed-call@1'], guarantees: [],
});
assert.equal(resolution.status, 'unavailable');
assert.equal(resolution.reference, null);
console.log(JSON.stringify({runtime: kind, version, nativeFeatures: features}));

import assert from 'node:assert/strict';
import {getEventListeners} from 'node:events';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';
import readline from 'node:readline';

const nativeBridge = process.argv[2] === '--native-bridge';
const faultOnly = process.argv[2] === '--fault-only';
const pendingBridge = new Map();
let bridgeSerial = 0;
if (nativeBridge) readline.createInterface({input: process.stdin}).on('line', line => {
  const reply = JSON.parse(line), pending = pendingBridge.get(reply.id);
  assert.ok(pending, 'unexpected host response');
  pendingBridge.delete(reply.id); pending(reply);
});

async function hostFetch(url, options) {
  const id = ++bridgeSerial;
  const answer = new Promise(resolve => pendingBridge.set(id, resolve));
  process.stdout.write('panel-fixture:' + JSON.stringify({id, url: url.href, method: options.method || 'GET',
    headers: options.headers, body: options.body ? Buffer.from(options.body).toString('base64') : ''}) + '\n');
  const result = await answer, bytes = Buffer.from(result.body, 'base64');
  return {status: result.status, ok: result.status >= 200 && result.status < 300,
    json: async () => JSON.parse(bytes.toString()), arrayBuffer: async () => Uint8Array.from(bytes).buffer};
}

const root = path.resolve('static'), encoder = new TextEncoder();
const manifest = fs.readFileSync('panel-application.json', 'utf8');
for (const origin of nativeBridge ? ['https://panel.invalid'] : ['https://panel.invalid', 'oa-panel://panel']) {
for (const mode of nativeBridge ? [process.argv[3]] : faultOnly ? ['callback-throw'] : [
  'ready', 'hidden', 'unready', 'closed', 'wrong-page', 'wrong-origin', 'bootstrap-refused',
  'load-then-ready', 'ready-after-budget', 'pagehide', 'replaced-during-visibility',
]) {
  let bootstrapCalls = 0, reads = 0, writes = 0, faults = 0, elapsed = 0, finishRead;
  let visibleReads = 0, waitTimers = 0, timedOut = false;
  // console.error lines the host wrote: a failure other than the host's EOF.
  const logged = [];
  const needsLoad = mode === 'load-then-ready' || mode === 'ready-after-budget';
  const answers = [];
  const originalDocument = {documentElement: {dataset: {ready: ['unready', 'pagehide'].includes(mode) ? '' : '1'}}};
  const loadedDocument = {documentElement: {dataset: {ready: ''}}};
  const replacement = {documentElement: {dataset: {ready: '1'}}};
  const watchers = new Set(), window = new EventTarget();
  const frame = Object.assign(new EventTarget(), {contentDocument: originalDocument, contentWindow: mode === 'closed' ? null : {
    location: new URL((mode === 'wrong-origin' ? origin.replace('://panel', '://foreign') : origin) +
      (mode === 'wrong-page' || needsLoad ? '/work' : '/credentials-page')),
  }});
  class MutationObserver {
    constructor(notify) { this.notify = notify; }
    observe(root, options) {
      assert.equal(root, frame.contentDocument.documentElement);
      assert.equal(options.attributes, true);
      assert.equal(options.attributeFilter.join(','), 'data-ready');
      watchers.add(this);
      if (mode === 'pagehide') queueMicrotask(() => window.dispatchEvent(new Event('pagehide')));
    }
    disconnect() { watchers.delete(this); }
  }
  Object.defineProperty(frame, 'src', {set(src) {
    if (!needsLoad) return;
    queueMicrotask(() => {
      frame.contentDocument = loadedDocument;
      frame.contentWindow.location = new URL(src);
      frame.dispatchEvent(new Event('load'));
      assert.equal(watchers.size, 1, 'load must start watching the new document');
      if (mode === 'ready-after-budget') elapsed = 10000;
      loadedDocument.documentElement.dataset.ready = '1';
      for (const observer of watchers) observer.notify();
    });
  }});
  const response = (status, body) => ({status, ok: status >= 200 && status < 300,
    json: async () => JSON.parse(body), arrayBuffer: async () => encoder.encode(body).buffer});
  const fetch = async (url, options) => {
    assert.equal(options.headers['X-Panel-Key'], 'fixture-key');
    assert.equal(url.protocol, new URL(origin).protocol);
    assert.equal(url.host, new URL(origin).host);
    if (url.pathname === '/native-host/visible' && mode === 'callback-throw') throw new Error('controlled callback failure');
    if (nativeBridge) {
      if (url.pathname === '/native-host/bootstrap') bootstrapCalls++;
      if (url.pathname === '/native-host/read') reads++;
      if (url.pathname === '/native-host/write') {
        if (url.searchParams.get('fault') === '1') { faults++; assert.equal(options.body.length, 0); }
        else { writes++; answers.push(JSON.parse(new TextDecoder().decode(options.body))); }
      }
      return hostFetch(url, options);
    }
    switch (url.pathname) {
      case '/native-host/bootstrap':
        bootstrapCalls++;
        if (mode === 'bootstrap-refused') return response(503, '');
        return response(200, JSON.stringify({application: 'openabstractions-panel', instance: 'service-issued', manifest}));
      case '/native-host/read':
        if (reads++ === 0) return response(200, JSON.stringify({id: '1', request: JSON.stringify({
          application: 'openabstractions-panel', verb: 'open', payload: {page: 'credentials'},
        })}));
        return new Promise(resolve => { finishRead = () => resolve(response(410, '')); });
      case '/native-host/write': {
        assert.equal(url.searchParams.get('call'), '1');
        if (url.searchParams.get('fault') === '1') { faults++; assert.equal(options.body.length, 0); }
        else { writes++; answers.push(JSON.parse(new TextDecoder().decode(options.body))); }
        // Wake the pending read after this response is accepted.
        setTimeout(() => finishRead?.(), 0);
        return response(204, '');
      }
      case '/native-host/visible':
        visibleReads++;
        if (mode === 'replaced-during-visibility') frame.contentDocument = replacement;
        return response(mode === 'hidden' ? 503 : 204, '');
      default: throw new Error(`unexpected route ${url.pathname}`);
    }
  };
  const context = vm.createContext({URL, Uint8Array, TextEncoder, TextDecoder, AbortController, MutationObserver, window,
    location: new URL(origin + '/native-host/shell?k=fixture-key'),
    document: {getElementById(id) { assert.equal(id, 'panel-content'); return frame; }},
    fetch, performance: {now() { return elapsed; }},
    setTimeout(callback, duration) {
      assert.equal(duration, 10000, 'only the UI allowance uses a timer');
      assert.equal(++waitTimers, 1, 'the shell must not poll for readiness');
      return setTimeout(() => { timedOut = true; callback(); }, 0);
    }, clearTimeout,
    console: {error: (...args) => logged.push(args)},
  });
  const modules = new Map();
  function load(filename) {
    if (modules.has(filename)) return modules.get(filename);
    const module = new vm.SourceTextModule(fs.readFileSync(filename, 'utf8'), {context, identifier: filename});
    modules.set(filename, module);
    return module;
  }
  // The host's ./sdk URL maps to the generated native-sdk resource directory.
  const hostFile = path.join(root, 'native-host.mjs');
  const host = new vm.SourceTextModule(fs.readFileSync(hostFile, 'utf8'), {context, identifier: hostFile});
  await host.link((specifier, owner) => {
    const target = owner.identifier === hostFile
      ? path.join(root, 'native-sdk', specifier.slice('./sdk/'.length))
      : specifier === '@openabstractions/download-request/internal'
        ? path.join(root, 'native-sdk/abstraction-download/javascript/js/abstraction/download/request/internal.mjs')
        : specifier === '@openabstractions/rights/internal'
          ? path.join(root, 'native-sdk/abstraction-rights/javascript/js/abstraction/rights/api/internal.mjs')
        : specifier === '@openabstractions/job-acceptance/internal'
          ? path.join(root, 'native-sdk/abstraction-job/javascript/js/abstraction/job/acceptance/internal.mjs')
        : path.resolve(path.dirname(owner.identifier), specifier);
    assert.ok(target.startsWith(root + path.sep), `module escaped resource closure: ${specifier}`);
    return load(target);
  });
  await host.evaluate({timeout: 10000});
  assert.equal(bootstrapCalls, 1, mode);
  if (mode === 'bootstrap-refused') {
    // A refused bootstrap is logged with its error, and nothing is read.
    assert.equal(reads, 0, mode);
    assert.equal(logged.length, 1, mode);
    assert.match(String(logged[0][1]?.message), /bootstrap answered 503/, mode);
    continue;
  }
  // The host's EOF (410) retires quietly.
  assert.equal(logged.length, 0, mode + ': ' + JSON.stringify(logged.map(args => String(args[1]))));
  assert.equal(writes, mode === 'callback-throw' ? 0 : 1, mode);
  assert.equal(faults, mode === 'callback-throw' ? 1 : 0, mode);
  const expectedDocument = needsLoad ? loadedDocument : mode === 'replaced-during-visibility' ? replacement : originalDocument;
  assert.equal(frame.contentDocument, expectedDocument, 'EOF must preserve the content GUI');
  assert.equal(watchers.size, 0, 'completed callback leaked an observer');
  assert.equal(getEventListeners(frame, 'load').length, 0, 'completed callback leaked a frame listener');
  assert.equal(getEventListeners(window, 'pagehide').length, 0, 'completed callback leaked a window listener');
  if (mode !== 'callback-throw') {
    const answer = answers[0];
    const ready = mode === 'ready' || mode === 'load-then-ready';
    assert.equal(answer.outcome, ready ? 'applied' : 'unavailable', mode);
    assert.equal(answer.reason === '', ready, mode);
    if (mode === 'load-then-ready') assert.equal(visibleReads, 1, mode);
    if (mode === 'ready-after-budget' || mode === 'pagehide') {
      assert.equal(visibleReads, 0, mode);
      assert.equal(timedOut, false, 'the controlled event must end the wait');
    }
    if (mode === 'replaced-during-visibility') assert.equal(answer.reason, 'Panel window is unavailable');
  }
}
}
console.log(nativeBridge ? 'PASS actual native host browser callback' : faultOnly ? 'two callback faults forwarded without fabricated result' : 'twenty-two retained UI/generated-result receiver controls passed');
if (nativeBridge) process.stdin.destroy();

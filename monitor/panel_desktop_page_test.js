require('../openabstractions-flat/abstraction-identity/javascript/test/runtime-isolation.mjs');
const assert = require('node:assert/strict');
const {readFileSync} = require('node:fs');
const {join} = require('node:path');
const test = require('node:test');
const {Script} = require('node:vm');

const bootstrap = new Script(readFileSync(join(__dirname, 'static', 'panel-desktop.js'), 'utf8'));
const origin = 'http://localhost:8123';
const session = 'ab'.repeat(32);
const storageKey = 'openabstractions.desktop-panel.session';
const panel = '<!doctype html><title>Permissions</title><div id="questions">Questions waiting</div>';

function goConst(file, name) {
  const source = readFileSync(join(__dirname, file), 'utf8');
  const marker = 'const ' + name + ' = `';
  const index = source.indexOf(marker);
  assert.notEqual(index, -1, name + ' is missing');
  const start = index + marker.length;
  return source.slice(start, source.indexOf('`', start));
}

function browser(address, config, storage = new Map(), responseAddress = address) {
  const calls = [];
  const events = [];
  const status = {textContent: 'Opening'};
  const location = new URL(address);
  location.replace = value => {
    events.push(['replace', value]);
    location.href = value;
  };

  function BrowserRequest(input, options) {
    if (typeof input === 'string') input = new URL(input, location.href);
    return new Request(input, options);
  }

  const context = {
    location, URL, Request: BrowserRequest, Headers,
    sessionStorage: {
      getItem: key => storage.get(key) || null,
      setItem: (key, value) => storage.set(key, value)
    },
    history: {replaceState: (_, title, value) => {
      events.push(['history', value]);
      location.href = value;
    }},
    document: {
      getElementById: id => {
        if (id === 'desktop-panel-start') return {textContent: JSON.stringify(config)};
        if (id === 'desktop-panel-status') return status;
        if (id === 'questions') return {scrollIntoView: () => events.push(['scroll', id])};
        return null;
      },
      open: () => events.push(['open']),
      write: value => events.push(['write', value]),
      close: () => events.push(['close'])
    },
    fetch: async request => {
      calls.push(request);
      return {
        ok: true, url: responseAddress, headers: new Headers({'Content-Type': 'text/html; charset=utf-8'}),
        text: async () => panel
      };
    }
  };
  context.window = context;
  return {context, calls, events, storage, status, run: () => bootstrap.runInNewContext(context)};
}

test('the one-time exchange stores only tab state and replaces the opening URL', async () => {
  const landing = origin + '/rights?k=panel';
  const tab = browser(origin + '/rights?t=spent', {session, landing});
  await tab.run();
  assert.equal(tab.storage.get(storageKey), session);
  assert.deepEqual(tab.events, [['replace', landing]]);
  assert.deepEqual(tab.calls, []);
  assert.equal(tab.context.location.search, '?k=panel');
});

test('a clean navigation and refresh load the normal Panel, keeping the session on its origin', async () => {
  const storage = new Map([[storageKey, session]]);
  const first = browser(origin + '/start?k=panel#questions', null, storage, origin + '/rights?k=panel');
  await first.run();
  assert.equal(first.calls[0].headers.get('Authorization'), 'Bearer ' + session);
  assert.equal(first.calls[0].mode, 'same-origin');
  assert.equal(first.calls[0].credentials, 'omit');
  assert.deepEqual(first.events, [['history', origin + '/rights?k=panel#questions'], ['open'], ['write', panel], ['close'], ['scroll', 'questions']]);

  const action = '/rights/requests?k=panel';
  const headers = {'X-Panel-Key': 'panel', 'Content-Type': 'application/json'};
  await first.context.fetch(action, {method: 'POST', headers, body: '{"option":"allow"}'});
  assert.equal(first.calls[1].url, origin + action);
  assert.equal(first.calls[1].headers.get('Authorization'), 'Bearer ' + session);
  assert.equal(first.calls[1].headers.get('X-Panel-Key'), 'panel');
  assert.equal(await first.calls[1].text(), '{"option":"allow"}');

  await first.context.fetch('http://localhost:8124/another-service');
  assert.equal(first.calls[2].headers.get('Authorization'), null);
  assert.equal(first.calls[2].headers.get('Cookie'), null);

  const refreshed = browser(first.context.location.href, null, storage);
  await refreshed.run();
  assert.equal(refreshed.calls[0].headers.get('Authorization'), 'Bearer ' + session);
  assert.deepEqual(refreshed.events.slice(0, 3), [['open'], ['write', panel], ['close']]);
});

test('a different port or empty origin storage cannot give the boot shell a document', async () => {
  const empty = browser(origin + '/rights?k=panel', null);
  await empty.run();
  assert.deepEqual(empty.calls, []);
  assert.match(empty.status.textContent, /again from the desktop/);

  const wrong = browser(origin + '/start?k=panel', null, new Map([[storageKey, session]]), 'http://localhost:8124/rights?k=panel');
  await wrong.run();
  assert.deepEqual(wrong.events, []);
  assert.equal(wrong.calls[0].mode, 'same-origin');
  assert.match(wrong.status.textContent, /again from the desktop/);
});

test('the Work button saves its bound result through the hydrated session', async () => {
  const workURL = origin + '/work?k=panel';
  const tab = browser(workURL, null, new Map([[storageKey, session]]));
  const fetchDocument = tab.context.fetch;
  const resultBytes = Uint8Array.from([0, 111, 97, 255]);
  let resultStatus = 200;
  let resultType = 'application/octet-stream';
  tab.context.fetch = async request => {
    if (new URL(request.url).pathname !== '/result') return fetchDocument(request);
    tab.calls.push(request);
    return new Response(resultBytes, {status: resultStatus, headers: {'Content-Type': resultType}});
  };

  const files = [], clicks = [], revokes = [], timers = [];
  tab.context.URL = class BrowserURL extends URL {
    static createObjectURL(blob) { files.push(blob); return 'blob:work-result'; }
    static revokeObjectURL(url) { revokes.push(url); }
  };
  tab.context.setTimeout = task => timers.push(task);
  tab.context.document.body = {append() {}};
  tab.context.document.createElement = type => ({
    children: [],
    append(child) { this.children.push(child); },
    setAttribute() {},
    click() { assert.equal(type, 'a'); clicks.push([this.href, this.download]); },
    remove() {}
  });
  await tab.run();
  assert.equal(tab.context.oaDesktopPanel, true);

  // Load the production Work controls and result-button code. The fixture
  // supplies only a row's existing binding and a transport response.
  Object.assign(tab.context, {
    key: 'panel', URLSearchParams, jobFinished: () => true, jobStateText: () => 'Done',
    binding: {endpoint: 'runtime', history: {LogicalOwner: 'owner'}},
    snapshot: {Label: 'A result', State: 'done', Receipt: {OperationID: 'job', LogicalOwner: 'owner', Identity: {Key: 'saved', HistoryEpoch: 'epoch'}}}
  });
  const work = goConst('work_page.go', 'workScript');
  const rows = work.slice(work.indexOf('function workRow('), work.indexOf('// --- Timeline:'));
  const inventory = work.slice(work.indexOf('const jobWaits='), work.indexOf('async function inventory(more)'));
  const fixture = goConst('logging_package.go', 'packageSaveScript') + rows + inventory + '\ninventoryRow(snapshot,binding);';
  const row = new Script(fixture).runInNewContext(tab.context);
  assert.equal(row.buttons[2].textContent, 'Download result');
  await row.buttons[2].onclick();

  const request = tab.calls[1];
  const url = new URL(request.url);
  assert.equal(url.pathname, '/result');
  assert.deepEqual(Object.fromEntries(url.searchParams), {key: 'saved', epoch: 'epoch', owner: 'owner', endpoint: 'runtime'});
  assert.equal(request.headers.get('X-Panel-Key'), 'panel');
  assert.equal(request.headers.get('Authorization'), 'Bearer ' + session);
  assert.equal(request.credentials, 'omit');
  assert.equal(url.href.includes(session), false);
  assert.deepEqual(new Uint8Array(await files[0].arrayBuffer()), resultBytes);
  assert.deepEqual(clicks, [['blob:work-result', 'operation-result.bin']]);
  timers[0]();
  assert.deepEqual(revokes, ['blob:work-result']);
  assert.equal(tab.context.location.href, workURL);
  assert.equal(row.status.textContent, 'The result is in your downloads.');

  resultStatus = 409;
  await row.buttons[2].onclick();
  resultStatus = 200;
  resultType = 'text/html';
  await row.buttons[2].onclick();
  assert.equal(clicks.length, 1);
  assert.equal(row.status.textContent, 'This result is unavailable.');
});

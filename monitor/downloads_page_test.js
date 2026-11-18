// Run with node monitor/downloads_page_test.js; no browser or service is started.
// Downloads (downloads_page.go; decisions/RULINGS-2026-11-23-downloads-page.md,
// ruling 6): rows render on arrival with the app, class, rate, time left and
// the service's reason; a failed row reads the service's message; the buttons
// follow each row's state; a grouped install opens to its files; the list
// rereads when the account's work changes and polls nothing; an older
// runtime's units show without app or rate.
require('../openabstractions-flat/abstraction-identity/javascript/test/runtime-isolation.mjs');
const fs = require('fs'), vm = require('./panel_record_test_helper.js').vm, assert = require('assert');
const { assertPanelRules } = require('./static/panel_rules.js');

function goConst(file, name) {
 const src = fs.readFileSync(__dirname + '/' + file, 'utf8');
 const marker = 'const ' + name + ' = `';
 const start = src.indexOf(marker);
 assert(start >= 0, name + ' not found in ' + file);
 return src.slice(start + marker.length, src.indexOf('`', start + marker.length));
}
const plain = goConst('panel_shell.go', 'plainScript').split('<script>')[1].split('</script>')[0];
const pageGo = fs.readFileSync(__dirname + '/downloads_page.go', 'utf8');
const markup = pageGo.slice(pageGo.indexOf('var downloadsPage'), pageGo.indexOf('const downloadsScript'));
assert(markup.includes('"Files your apps and OpenAbstractions download."'), 'the page caption');
assert(markup.includes('pageOwnsReady('), 'Downloads owns its readiness');
assert(!/Refresh|Next page/.test(markup), 'Downloads updates live: no Refresh button');
const script = goConst('downloads_page.go', 'downloadsScript');
assert(!/['"](pool|intent|network|server|backoff|group|dependency)[:'"]/.test(script), 'the page maps no waiting word: the service\'s reason is the text');

class FakeNode {
 constructor(tag) { this.tagName = String(tag).toUpperCase(); this.textContent = ''; this.className = ''; this.title = ''; this.hidden = false; this.disabled = false; this.children = []; this.attrs = {}; this.listeners = {}; }
 replaceChildren(...v) { this.children = [...v]; for (const c of v) c.parentNode = this; }
 append(...v) { for (const c of v) { if (c && c.parentNode && c.parentNode !== this) c.parentNode.removeChild(c); this.children.push(c); if (c && typeof c === 'object') c.parentNode = this; } }
 removeChild(c) { this.children = this.children.filter(x => x !== c); c.parentNode = null; return c; }
 setAttribute(k, v) { this.attrs[k] = String(v); if (k === 'role') this.role = String(v); }
 getAttribute(k) { return this.attrs[k]; }
 removeAttribute(k) { delete this.attrs[k]; }
 addEventListener(type, fn) { (this.listeners[type] = this.listeners[type] || []).push(fn); }
}
const fields = new Map();
// allRows is every listed row: Now, then Stopped, then Finished.
function allRows() { return ['downloads-list', 'downloads-stopped-rows', 'downloads-done'].flatMap(id => element(id).children); }
function element(id) { if (!fields.has(id)) fields.set(id, new FakeNode(id === 'downloads-more' ? 'button' : 'div')); return fields.get(id); }

const GB = 1024 ** 3, MB = 1024 ** 2;
const row = (head, extra) => ({ Head: head, Group: false, ApplicationTitle: 'ComfyUI', State: 'running', Progress: { Done: 0, Total: 0 }, Operations: 1, Complete: true, ScheduleClass: 'normal', Raised: false, Paused: false, CancellationRequested: false, ...extra });
const rows = [
 row('op-1', { Label: 'Flux model', State: 'running', ScheduleClass: 'interactive', Progress: { Done: 3 * GB, Total: 6 * GB }, BytesPerSecond: 12.5 * MB, SecondsLeft: 256 }),
 row('op-2', { ApplicationTitle: 'OpenAbstractions', Label: 'llama.cpp engine', State: 'pending', ScheduleClass: 'background', Waiting: 'pool:ahead:2', Reason: '2 downloads ahead' }),
 row('op-3', { ApplicationTitle: 'Setup', Label: 'Z-Image-Turbo', Group: true, Operations: 4, Paused: true, Waiting: 'intent:paused', Reason: 'Paused', Progress: { Done: 400, Total: 1000 } }),
 row('op-4', { ApplicationTitle: 'Painter', Label: 'SDXL', State: 'running', ScheduleClass: 'interactive', Raised: true, Progress: { Done: 1 * GB, Total: 7 * GB }, BytesPerSecond: 40 * MB, SecondsLeft: 9000 }),
 row('op-5', { ApplicationTitle: 'Ollama', Label: '', State: 'failed', Failure: { Message: 'Refused: address is on your local network' }, Refusal: 'local_network' }),
];
// A download the service retries after a refusal reads its reason and the
// last failure's message.
const retrying = row('op-7', { ApplicationTitle: 'Ollama', Label: 'Shared model', State: 'pending', Waiting: 'backoff:retry:1', Reason: 'Trying again in 3 s', Failure: { Message: 'download attempt failed: Refused: address is on your local network' }, Refusal: 'local_network' });
let listPage = { Outcome: 'page', Rows: rows, Next: '', Complete: true };
const node = (id, label, state, depth, done, total) => ({ Snapshot: { Label: label, State: state, Progress: { Done: done, Total: total }, Receipt: { OperationID: id } }, Depth: depth });
const unitTree = { Outcome: 'observed', Complete: true, Nodes: [
 node('op-3', 'Diffusion model', 'running', 0, 300, 400), node('op-3b', 'Text encoder', 'running', 1, 100, 300),
 node('op-3c', 'Image decoder', 'pending', 1, 0, 200), node('op-3d', 'Tokenizer', 'complete', 1, 100, 100)] };
const calls = [], posts = [], unitReads = [];
let replies = [];
let intervals = [];
const followers = [], follows = [];
let changeN = 0;
let now = 1_000_000;
const RealDate = Date;
class FakeDate extends RealDate { static now() { return now; } }
const store = new Map();
const context = {
 URLSearchParams, localStorage: { getItem: k => store.has(k) ? store.get(k) : null, setItem: (k, v) => store.set(k, String(v)) }, console, Date: FakeDate, Math, Number, JSON, String, Promise, Set, Map, Error, Object, Array, setImmediate, addEventListener() {},
 document: { getElementById: element, createElement: t => new FakeNode(t), visibilityState: 'visible', addEventListener() {}, documentElement: { dataset: {} } },
 location: { search: '?k=test', href: '' },
 setInterval: fn => { intervals.push(fn); return intervals.length; }, clearInterval() {}, setTimeout: (fn) => { fn(); return 1; },
 fetch: async (path, opts) => {
  const reply = v => ({ ok: true, json: async () => v });
  if (path.startsWith('/downloads/rows')) {
   if (opts && opts.body) { posts.push(JSON.parse(opts.body)); return reply(replies.shift()); }
   calls.push(path); if (Array.isArray(listPage)) return reply(listPage[Number(path.split('cursor=')[1] || 0)]); return reply(listPage);
  }
  if (path === '/activity/changes') {
   const body = JSON.parse(opts.body); follows.push(body);
   if (body.wait_ms === 0) return reply({ after: 'a0', sections: [] });
   return new Promise(done => followers.push(sections => done(reply({ after: 'a' + (++changeN), sections }))));
  }
  if (path.startsWith('/account-work?unit=')) { unitReads.push(path); return reply(unitTree); }
  if (path.startsWith('/runtime')) return reply({ running: true });
  // The network folder: the stored setting, then the probe's answer.
  if (path === '/settings/archive') return reply({ folder: '\\\\homestore\\models', keep: true, network: true });
  if (path === '/settings/archive?probe=1') return reply({ folder: '\\\\homestore\\models', keep: true, network: true, reachable: true, free: 1.2 * 1024 * GB });
  throw Error('unexpected ' + path);
 },
};
context.window = context;
vm.runInNewContext(plain, context);
vm.runInNewContext(goConst('service_page.go', 'serviceCommonScript') + script, context);

const settle = async () => { for (let i = 0; i < 6; i++) await new Promise(r => setImmediate(r)); };
// change answers the page's waiting long-poll with sections.
const change = async (sections = ['account']) => { await settle(); assert(followers.length, 'the page waits on the change long-poll'); followers.shift()(sections); await settle(); };
const visible = r => Object.entries(r.buttons).filter(([, b]) => !b.hidden).map(([, b]) => b.textContent);
(async () => {
 await context.downloadsReady; await settle();
 assert.strictEqual(context.document.documentElement.dataset.ready, '1', 'Downloads marks itself ready after its first read');
 assert.deepStrictEqual(calls, ['/downloads/rows?cursor='], 'the first page reads on arrival');
 const list = allRows();
 assert.strictEqual(list.length, 5);
 assert.strictEqual(element('downloads-empty').hidden, true);
 assert.deepStrictEqual(list.map(r => r.label.textContent), ['Flux model', 'llama.cpp engine', 'Z-Image-Turbo', 'SDXL', 'Unlabelled download']);
 assert.deepStrictEqual(list.map(r => r.caption.textContent), [
  'ComfyUI · Interactive · Downloading · 3 GB of 6 GB · 12.5 MB/s · 5 min left',
  'OpenAbstractions · Background · 2 downloads ahead',
  'Setup · Paused · 400 bytes of 0.98 KB',
  'Painter · Interactive · Downloading · 1 GB of 7 GB · 40 MB/s · 2 h 30 min left',
  'Ollama · Failed · Refused: address is on your local network',
 ]);
 assert.deepStrictEqual(list.map(r => r.label.title), ['op-1', 'op-2', 'op-3', 'op-4', 'op-5'], 'the id sits on the title only');
 assert.strictEqual(element('downloads-list').children.length, 4, 'work in progress is under Now');
 assert.deepStrictEqual(element('downloads-stopped-rows').children.map(r => r.download.Head), ['op-5'], 'a failed download is under Stopped');
 assert.strictEqual(element('downloads-stopped-group').hidden, false);
 const archiveRow = element('downloads-archive-top').children[0].children[1];
 assert.strictEqual(element('downloads-archive-top').hidden, false, 'a set network folder leads the page');
 assert.deepStrictEqual(archiveRow.children[0].children.map(c => c.textContent), ['homestore › models', 'Reachable · 1.2 TB free · Models are saved here and read from here first']);
 // The progress bar shows on unfinished rows with a known total.
 assert.deepStrictEqual(list.map(r => r.bar.hidden), [false, true, false, false, true]);
 assert.strictEqual(list[0].bar.max, 6 * GB);
 assert.strictEqual(list[0].bar.value, 3 * GB);
 // Buttons per state: Pause on a live unpaused row, Download now only on a waiting one,
 // Resume on a paused one, Download now gone once raised, none on a failed one.
 assert.deepStrictEqual(list.map(visible), [
  ['Pause', 'Cancel'],
  ['Pause', 'Download now', 'Cancel'],
  ['Resume', 'Cancel'],
  ['Pause', 'Cancel'],
  ['Try again', 'Remove from list'],
 ]);
 // A row whose cancellation was asked offers nothing and reads Cancelling.
 assert.strictEqual(context.dlShow(retrying).caption.textContent, 'Ollama · Trying again in 3 s · download attempt failed: Refused: address is on your local network');
 // A finished transfer the disk has no room for waits; it reads as waiting
 // with its plain line and keeps Download now, Pause and Cancel.
 const space = context.dlShow(row('op-8', { ApplicationTitle: 'OpenAbstractions', Label: 'Qwen4 35B Heretic', State: 'running', Waiting: 'disk:space', Reason: 'Waiting for space', Progress: { Done: 10, Total: 10 }, Failure: { Classification: 'retryable', Message: 'Needs 1.2 GiB more free space on C: to finish.' } }));
 assert.strictEqual(space.caption.textContent, 'OpenAbstractions · Waiting for space · 10 bytes · Needs 1.2 GiB more free space on C: to finish.');
 assert.deepStrictEqual(visible(space), ['Pause', 'Download now', 'Cancel']);
 const asked = context.dlShow(row('op-6', { Label: 'Big file', CancellationRequested: true }));
 assert.deepStrictEqual(visible(asked), []);
 assert.strictEqual(asked.caption.textContent, 'ComfyUI · Cancelling');

 // Each button posts its action on the row's head and writes one sentence.
 const said = [
  ['pause', 0, 'requested', 'Pause requested.'],
  ['raise', 1, 'requested', 'This download goes ahead of the others now.'],
  ['resume', 2, 'requested', 'Resume requested.'],
  ['cancel', 3, 'requested', 'Cancellation requested; the app that asked for it sees the end.'],
  ['pause', 0, 'already_terminal', 'Already finished; nothing was changed.'],
  ['pause', 0, 'cancel_requested', 'Cancellation was already requested; nothing was changed.'],
  ['pause', 0, 'unsupported', 'This download cannot be paused; nothing was changed.'],
  ['raise', 1, 'unsupported', 'This download cannot be moved ahead; nothing was changed.'],
  ['pause', 0, 'unknown', 'The runtime no longer holds this download.'],
  ['pause', 0, 'forbidden', 'You hold no rule for this; nothing was changed.'],
  ['pause', 0, 'invalid', 'The runtime rejected this request.'],
  ['pause', 0, 'unavailable', 'The runtime could not obtain an outcome; nothing was changed. Try again.'],
 ];
 for (const [action, i, outcome, sentence] of said) {
  const target = allRows()[i];
  replies.push({ Outcome: outcome });
  await target.buttons[action].onclick({ preventDefault() {} });
  assert.deepStrictEqual(posts[posts.length - 1], { operation: target.download.Head, action });
  assert.strictEqual(allRows()[i], target, 'the row stays after the reread');
  assert.strictEqual(target.status.textContent, sentence, action + ' ' + outcome);
 }

 // A stopped download that kept bytes says how much, and offers Try again
 // and a Delete partial file that names its size.
 const kept = context.dlShow(row('op-9', { ApplicationTitle: 'OpenCode', Label: 'Qwen4 35B Heretic', State: 'cancelled', PartialBytes: 21.4 * GB, Progress: { Done: 21.4 * GB, Total: 36 * GB } }));
 assert.match(kept.caption.textContent, /^OpenCode · Cancelled( \w+ \d+)? · 21\.4 GB kept on this computer$/);
 assert.deepStrictEqual(visible(kept), ['Try again', 'Delete partial file (21.4 GB)']);
 assert.strictEqual(context.dlHidden(kept.download, new Set(['op-9']), Date.now() + 1), false, 'Remove from list and Clear finished never hide kept bytes');
 const stopped = allRows()[4];
 for (const [action, reply, sentence] of [
  ['restart', { Outcome: 'restarted', Operation: 'op-10', KeptBytes: 21.4 * GB }, 'Downloading again from the 21.4 GB kept.'],
  ['restart', { Outcome: 'not_permitted', Reason: "Ollama isn't allowed to download files. Turn on Download files for Ollama on the Apps page, then try again." }, "Ollama isn't allowed to download files. Turn on Download files for Ollama on the Apps page, then try again."],
  ['delete', { Outcome: 'deleted', Freed: 21.4 * GB }, 'Deleted 21.4 GB of partial files.'],
  ['delete', { Outcome: 'in_use' }, 'A download is using these files; nothing was deleted.'],
 ]) {
  replies.push(reply);
  const pressed = stopped.buttons[action].onclick({ preventDefault() {} });
  if (action === 'delete') assert.strictEqual(stopped.status.textContent, 'Waiting for your answer', 'a held delete shows it waits');
  await pressed;
  assert.deepStrictEqual(posts[posts.length - 1], { operation: 'op-5', action });
  assert.strictEqual(stopped.status.textContent, sentence, action + ' ' + reply.Outcome);
 }

 // A finished row names where its bytes came from, and nothing for a word it does not know.
 assert.match(context.dlShow(row('op-11', { ApplicationTitle: 'OpenCode', Label: 'Qwen4', State: 'complete', Source: 'internet', Progress: { Done: GB, Total: GB } })).caption.textContent, / · From the internet$/);
 assert.doesNotMatch(context.dlShow(row('op-12', { ApplicationTitle: 'OpenCode', Label: 'Qwen4', State: 'complete', Source: 'moon', Progress: { Done: GB, Total: GB } })).caption.textContent, /moon/);

 // A grouped install is one expander row that opens to its files.
 const group = allRows()[2];
 assert.strictEqual(group.tagName, 'DETAILS');
 group.open = true;
 await group.listeners.toggle[0]();
 assert.deepStrictEqual(unitReads, ['/account-work?unit=op-3']);
 const files = group.body.children;
 assert.deepStrictEqual(files.map(f => f.children[0].children[0].textContent), ['Diffusion model', 'Text encoder', 'Image decoder', 'Tokenizer']);
 assert.deepStrictEqual(files.map(f => f.children[0].children[1].textContent), ['Downloading · 75%', 'Downloading · 33%', 'Waiting', 'Done']);
 assert.strictEqual(files[1].children[0].style.marginLeft, '24px', 'a file is indented by its depth');

 // The list rereads when the account's work changes, and only then.
 assert.strictEqual(intervals.length, 0, 'the page sets no timer');
 const before = calls.length;
 await change();
 assert.strictEqual(calls.length, before + 1, 'a change to the account work rereads the list');
 assert(unitReads.length > 1, 'an open group rereads its files with the list');
 listPage = { Outcome: 'page', Rows: [row('op-1', { Label: 'Flux model', State: 'complete', Progress: { Done: 6 * GB, Total: 6 * GB } })], Next: '', Complete: true };
 await change(['inventory']);
 assert.strictEqual(allRows().length, 1);
 assert.strictEqual(allRows()[0].caption.textContent, 'ComfyUI · Done · 6 GB');
 const quiet = calls.length;
 await change(['grants']);
 assert.strictEqual(calls.length, quiet, 'a change elsewhere reads nothing');
 assert.strictEqual(follows[follows.length - 1].after, 'a' + changeN, 'the follow sends back its token');

 // An empty list reads one sentence.
 listPage = { Outcome: 'page', Rows: [], Next: '', Complete: true };
 now += 5000; await change();
 assert.strictEqual(allRows().length, 0);
 assert.strictEqual(element('downloads-empty').hidden, false);
 // A refused read says so in the status line.
 listPage = { Outcome: 'forbidden', Rows: [], Next: '', Complete: false };
 now += 5000; await change();
 assert.strictEqual(element('downloads-status').textContent, 'You hold no rule to read downloads; nothing was listed.');
 assert.strictEqual(element('downloads-empty').hidden, true);

 // An older runtime's units: no app, class, rate or time left, Cancel only.
 listPage = { Outcome: 'page', Activity: true, Next: '', Complete: true, Rows: [
  { Head: 'op-9', Group: false, ApplicationTitle: '', State: 'running', Progress: { Done: 1, Total: 4 }, Operations: 1, Complete: true, ScheduleClass: '', Label: 'Model file', Waiting: 'network:metered' }] };
 now += 5000; await change();
 const older = allRows()[0];
 assert.strictEqual(older.caption.textContent, 'Downloading · 1 byte of 4 bytes');
 assert.deepStrictEqual(visible(older), ['Cancel']);
 assert.strictEqual(element('downloads-status').textContent, 'This runtime lists its background work without apps, speeds or times.');

 // The rendered page keeps the Panel rules.
 // 500 jobs: work in progress first, an action on every row, and Clear
 // finished leaves the live row.
 // 500 jobs over 62 days: work in progress first, finished rows newest first
 // with their time, the last 30 days until Show earlier, and an action on every
 // row. Clear finished hides finished rows only; a row that finishes later
 // shows again.
 now = 200 * 24 * 3600 * 1000;
 const hour = 3600 * 1000, at = ms => new RealDate(ms).toISOString();
 const many = [];
 for (let i = 499; i >= 0; i--) many.push(row('done-' + i, { Label: 'Model ' + i, State: i % 10 ? 'complete' : 'failed', UpdatedAt: at(now - i * 3 * hour), Failure: i % 10 ? undefined : { Message: 'Needs 2.0 GiB more free space on this disk to finish.' } }));
 many.splice(250, 0, row('live', { Label: 'Qwen', State: 'running', Waiting: 'delivery', Reason: 'Checking', Progress: { Done: 10, Total: 10 } }));
 // The runtime lists in its own order over two pages; the newest rows sit on
 // the second, and the Panel orders across both.
 listPage = [{ Outcome: 'page', Rows: many.slice(0, 300), Next: '1', Complete: false }, { Outcome: 'page', Rows: many.slice(300), Next: '', Complete: true }];
 now += 5000; await change();
 let big = allRows();
 assert.strictEqual(big.length, 241, 'finished rows of the last 30 days');
 assert.deepStrictEqual(big.slice(0, 3).map(r => r.download.Head), ['live', 'done-0', 'done-10'], 'work in progress first, then stopped newest first');
 assert.deepStrictEqual(element('downloads-done').children.slice(0, 2).map(r => r.download.Head), ['done-1', 'done-2'], 'finished newest first');
 assert.strictEqual(big[0].caption.textContent, 'ComfyUI · Checking · 10 bytes');
 assert(/^ComfyUI · Finished /.test(element('downloads-done').children[0].caption.textContent));
 assert(big.every(r => visible(r).length > 0), 'every row has an action');
 assert.strictEqual(element('downloads-more-row').hidden, false);
 await element('downloads-more').onclick(); await settle();
 assert.strictEqual(allRows().length, 501, 'Show earlier lists the rest');
 await element('downloads-clear').onclick(); await settle();
 assert.deepStrictEqual(allRows().map(r => r.download.Head), ['live'], 'Clear list leaves work in progress');
 now += hour;
 listPage = { Outcome: 'page', Rows: [...many.filter(r => r.Head !== 'live'), row('live', { Label: 'Qwen', State: 'complete', UpdatedAt: at(now) })], Next: '', Complete: true };
 now += 5000; await change();
 assert.deepStrictEqual(allRows().map(r => r.download.Head), ['live'], 'a row that finishes later shows again');
 store.clear();

 // The rendered page keeps the Panel rules.
 listPage = { Outcome: 'page', Rows: rows, Next: '', Complete: true };
 now += 5000; await change();
 element('downloads-status').role = 'status';
 const section = Object.assign(new FakeNode('section'), { children: [element('downloads-status'), element('downloads-empty'), element('downloads-list'), element('downloads-more')] });
 assertPanelRules([section], 'Downloads', { naming: true });
 console.log('downloads page: ok');
})().catch(e => { console.error(e); process.exit(1); });

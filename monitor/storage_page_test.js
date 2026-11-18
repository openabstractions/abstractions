// Run with node monitor/storage_page_test.js; no browser or service is started.
// Storage (storage_page.go; rulings 2026-11-22, STORAGE-HOLDS-AND-QUOTA): one
// caption, state on arrival, each app's share, the per-app limit off by
// default, models and unused files with an inline Remove confirmation, and
// the line that says the runtime asked whether the Panel may remove.
require('../openabstractions-flat/abstraction-identity/javascript/test/runtime-isolation.mjs');
const fs = require('fs'), vm = require('./panel_record_test_helper.js').vm, assert = require('assert');
const go = fs.readFileSync(__dirname + '/storage_page.go', 'utf8');
const script = go.split('<script>')[1].split('</script>')[0];
{
 const markup = go.slice(go.indexOf('var storagePage')).split('<script>')[0];
 assert(markup.includes(`"Space apps and models use on this device."`), 'the page caption');
 assert(!/Refresh/.test(markup), 'no Refresh button');
 assert(markup.includes('<option value="">Off</option>'), 'the per-app limit starts at Off');
}
const shellGo = fs.readFileSync(__dirname + '/panel_shell.go', 'utf8');
const plainMarker = 'const plainScript = `';
const plainStart = shellGo.indexOf(plainMarker) + plainMarker.length;
const plainScript = shellGo.slice(plainStart, shellGo.indexOf('`', plainStart)).split('<script>')[1].split('</script>')[0];

class FakeNode {
 constructor(tag) { this.tagName = String(tag).toUpperCase(); this.value = ''; this.textContent = ''; this.className = ''; this.disabled = false; this.hidden = false; this.children = []; this.attrs = {}; this.listeners = {}; this.dataset = {}; this.options = []; }
 replaceChildren(...v) { this.children = [...v]; }
 append(...v) { for (const c of v) { this.children.push(c); if (c && c.tagName === 'OPTION') this.options.push(c); } }
 setAttribute(k, v) { this.attrs[k] = String(v); if (k === 'data-state') this.dataset.state = String(v); }
 getAttribute(k) { return this.attrs[k]; }
 removeAttribute(k) { delete this.attrs[k]; }
 addEventListener(type, fn) { (this.listeners[type] = this.listeners[type] || []).push(fn); }
 dispatch(type) { return Promise.all((this.listeners[type] || []).map(fn => fn())); }
}
const fields = new Map();
function element(id) { if (!fields.has(id)) fields.set(id, new FakeNode('div')); return fields.get(id); }
const budget = element('storage-budget');
for (const v of ['', '1073741824', '4294967296', '17179869184']) { const o = new FakeNode('option'); o.value = v; budget.append(o); }

const calls = [], bodies = [], timers = [];
// due answers the timer the page has pending and its time.
const due = () => timers.filter(x => x.fn);
// fire runs the pending timer as its time comes.
const fire = () => { const [x] = due(); const fn = x.fn; x.fn = null; fn(); };
const usage = { outcome: 'available', free: 120e9, floor: 1073741824, unattributed: 0, apps: [
 { program: 'C:\\Program Files\\ComfyUI\\ComfyUI.exe', bytes: 3e9, objects: 12 },
 { program: 'C:\\Users\\p\\AppData\\Local\\Programs\\opencode\\opencode.exe', bytes: 2e6, objects: 1 }] };
const ticket = ['sha256:' + 'a'.repeat(64), 'b'.repeat(64), 'c'.repeat(32), '2100000000', 'd'.repeat(64)].join('.');
const candidates = { rows: [
 { name: 'Qwen3-8B-Q4_K_M.gguf', kind: 'model', bytes: 5368709120, ready: true, target: ticket },
 { name: 'Stored file', kind: 'file', bytes: 2e6, ready: false }] };
const inventory = { classes: [{ class: 'data', bytes: 1000 }, { class: 'tmp', bytes: 0 }, { class: 'cache', bytes: 2e6 }], unclassified: 0,
 disk: { volume: 'C:', free_bytes: 120e9 }, large: [], matches: [] };
const replies = {
 '/storage/usage': [usage, usage, usage],
 '/settings/typed': [{ snapshot: { revision: 'r1', entries: [] } }, { outcome: 'applied' }, { snapshot: { revision: 'r2', entries: [] } }],
 '/storage/candidates': [candidates],
 '/storage/inventory': [inventory],
 '/storage/logs': [{ outcome: 'available', usage: { retained_bytes: 0 } }],
};
const context = {
 URLSearchParams, console, Date, Math, Number, JSON, String, Promise, Set, Object, Array,
 document: { getElementById: element, createElement: t => new FakeNode(t), createTextNode: t => ({ textContent: t }), visibilityState: 'visible', documentElement: { dataset: {} },
  addEventListener: () => {} },
 location: { search: '?k=test' },
 // The test clock: a page timer runs only when the test says its time came.
 setTimeout: (fn, ms) => { timers.push({ fn, ms }); return timers.length; },
 clearTimeout: id => { if (id && timers[id - 1]) timers[id - 1].fn = null; },
 fetch: async (path, opts) => {
  assert.strictEqual(opts.headers['X-Panel-Key'], 'test');
  calls.push(path); if (opts.body) bodies.push(JSON.parse(opts.body));
  const queue = replies[path.split('?')[0]];
  if (!queue || !queue.length) throw new Error('no reply queued for ' + path);
  return { ok: true, json: async () => queue.shift() };
 },
};
context.window = context;
vm.runInNewContext(plainScript, context);
vm.runInNewContext(script, context);
const text = id => element(id).textContent;
const settle = () => new Promise(r => setTimeout(r, 0));

(async () => {
 await context.storageReady;
 assert.deepStrictEqual(calls.slice().sort(), ['/settings/typed?action=user', '/storage/candidates', '/storage/inventory', '/storage/logs', '/storage/usage'], 'every group reads on arrival');
 // The disk rows and each app's share show on arrival.
 assert.strictEqual(text('storage-floor-size'), context.oaBytes(1073741824));
 assert.strictEqual(text('storage-disk-status'), '');
 const apps = element('storage-apps-rows').children;
 assert.strictEqual(apps.length, 2);
 assert.strictEqual(apps[0].label.textContent, 'ComfyUI');
 assert.strictEqual(apps[0].caption.textContent, '12 files');
 assert.strictEqual(apps[1].caption.textContent, '1 file');
 assert.strictEqual(budget.value, '', 'the limit reads Off by default');
 assert.strictEqual(budget.disabled, false);
 // A model with Remove; a file still being checked has none.
 const rows = element('storage-models-rows').children;
 assert.strictEqual(rows[0].label.textContent, 'Qwen3-8B-Q4_K_M.gguf');
 assert.strictEqual(rows[0].caption.textContent, 'Model file');
 assert.strictEqual(rows[0].control.children.length, 2, 'size and Remove');
 assert.strictEqual(rows[1].caption.textContent, 'Checking whether an app uses it');
 assert.strictEqual(rows[1].control.children.length, 1, 'no Remove before the check');
 // Remove opens a confirmation in the row and calls nothing.
 const before = calls.length;
 await rows[0].control.children[1].dispatch('click');
 assert.strictEqual(calls.length, before, 'opening confirmation never calls Remove');
 assert.match(rows[0].caption.textContent, /^Remove Qwen3-8B-Q4_K_M\.gguf \(5 GB\)\? This can't be undone\.$/);
 const [confirm] = rows[0].control.children;
 // The first removal is refused while the runtime's question is open; the
 // line tells the person to allow it and select Remove again.
 replies['/storage/remove'] = [{ outcome: 'forbidden' }];
 replies['/storage/candidates'] = [candidates];
 replies['/storage/inventory'] = [inventory];
 await confirm.dispatch('click'); await settle(); await settle();
 assert.deepStrictEqual(bodies.at(-1), { target: ticket }, 'only the ticket is sent');
 assert.match(text('storage-models-status'), /^It wasn't removed\. If OpenAbstractions asked whether the Panel may remove models and files, choose Allow, then select Remove again\.$/);
 assert.strictEqual(element('storage-models-status').dataset.state, 'error');
 // After Allow, the removal goes ahead and says what was freed.
 const again = element('storage-models-rows').children[0];
 await again.control.children[1].dispatch('click');
 replies['/storage/remove'] = [{ outcome: 'removed' }];
 replies['/storage/candidates'] = [{ rows: [] }];
 replies['/storage/inventory'] = [inventory];
 await again.control.children[0].dispatch('click'); await settle(); await settle();
 assert.strictEqual(text('storage-models-status'), 'Removed Qwen3-8B-Q4_K_M.gguf. 5 GB is free again.');
 // The per-app limit writes storage_app_budget through the settings service.
 budget.value = '4294967296';
 await budget.dispatch('change'); await settle();
 assert.deepStrictEqual(bodies.at(-1), { revision: 'r1', changes: [{ key: 'storage_app_budget', set: { kind: 'bytes', bytes: 4294967296 } }] });
 assert.strictEqual(text('storage-budget-status'), 'Each app can store up to '+context.oaBytes(4294967296)+' here.');
 // m-2: with a download archive, a model row offers Copy to archive, shows
 // the copy until the runtime verifies it, then Remove from this PC.
 const model = { name: 'Qwen3-8B-Q4_K_M.gguf', kind: 'model', bytes: 5368709120, ready: true, target: ticket, digest: 'sha256:' + 'a'.repeat(64) };
 const answered = (state, token, done) => ({ outcome: 'answered', state, token, done, total: model.bytes });
 replies['/storage/candidates'] = [{ rows: [model] }];
 replies['/storage/archive'] = [answered('absent', 'absent', 0)];
 await context.storageCandidates(); await settle(); await settle();
 let row = element('storage-models-rows').children[0];
 assert.deepStrictEqual(row.control.children.map(c => c.textContent), [context.oaBytes(model.bytes), 'Copy to archive', 'Remove']);
 replies['/storage/archive'] = [answered('copying', 'copying:40', 2147483648), answered('in_archive', 'in_archive', model.bytes)];
 await row.control.children[1].dispatch('click'); await settle(); await settle(); await settle();
 assert.deepStrictEqual(bodies.slice(-2), [{ action: 'copy', digest: model.digest }, { action: 'read', digest: model.digest, seen: 'copying:40' }], 'the row waits on the copy it started');
 assert.strictEqual(row.caption.textContent, 'Model file · Kept in your download archive');
 assert.deepStrictEqual(row.control.children.map(c => c.textContent), [context.oaBytes(model.bytes), 'Remove from this PC', 'Remove']);
 await row.control.children[1].dispatch('click');
 assert.strictEqual(row.caption.textContent, 'Remove Qwen3-8B-Q4_K_M.gguf (' + context.oaBytes(model.bytes) + ') from this PC? Your download archive keeps a copy.');
 // The removal checks the whole archive copy; the row waits for its outcome.
 replies['/storage/archive'] = [{ outcome: 'verifying' }, { ...answered('verifying', 'verifying:50', 2684354560), removal: 'verifying' }, { outcome: 'answered', removal: 'removed' }];
 replies['/storage/candidates'] = [{ rows: [] }];
 replies['/storage/usage'] = [usage];
 replies['/storage/inventory'] = [inventory];
 await row.control.children[0].dispatch('click'); await settle(); await settle(); await settle(); await settle();
 assert.deepStrictEqual(bodies.slice(-3), [{ action: 'remove', target: ticket }, { action: 'read', digest: model.digest, seen: '' }, { action: 'read', digest: model.digest, seen: 'verifying:50' }],
  'only the ticket is sent to remove, then the row waits on the check');
 assert.strictEqual(text('storage-models-status'), 'Removed Qwen3-8B-Q4_K_M.gguf from this PC. ' + context.oaBytes(model.bytes) + ' is free again. Your download archive keeps a copy.');
 // Recheck: on first open a row still checking becomes removable without a
 // second visit, at the time the runtime named.
 timers.length = 0;
 const checking = { name: 'Stored file', kind: 'file', bytes: 2e6, ready: false };
 const ready = { ...checking, ready: true, target: ticket };
 replies['/storage/candidates'] = [{ rows: [checking], recheck_ms: 31000 }];
 await context.storageCandidates(); await settle();
 row = element('storage-models-rows').children[0];
 assert.strictEqual(row.caption.textContent, 'Checking whether an app uses it');
 assert.deepStrictEqual(due().map(x => x.ms), [31000], 'one list again, at the due time');
 replies['/storage/candidates'] = [{ rows: [ready], recheck_ms: 60000 }];
 fire(); await settle(); await settle();
 row = element('storage-models-rows').children[0];
 assert.strictEqual(row.caption.textContent, 'No app uses it');
 assert.strictEqual(row.control.children[1].textContent, 'Remove', 'removable without a second visit');
 assert.deepStrictEqual(due().map(x => x.ms), [60000], 'a ready row keeps its check fresh');
 // A click ten minutes later is carried out: the row reads Checking while
 // the runtime makes its fresh pair, then says what was freed.
 for (let i = 0; i < 10; i++) {
  replies['/storage/candidates'] = [{ rows: [ready], recheck_ms: 60000 }];
  fire(); await settle(); await settle();
 }
 row = element('storage-models-rows').children[0];
 await row.control.children[1].dispatch('click');
 let answer;
 replies['/storage/remove'] = [new Promise(r => { answer = r; })];
 replies['/storage/candidates'] = [{ rows: [], recheck_ms: 60000 }];
 replies['/storage/usage'] = [usage];
 replies['/storage/inventory'] = [inventory];
 const confirming = row.control.children[0].dispatch('click'); await settle();
 assert.strictEqual(row.caption.textContent, 'Checking whether an app uses it', 'the click waits under the checking words');
 answer({ outcome: 'removed' }); await confirming; await settle(); await settle();
 assert.strictEqual(text('storage-models-status'), 'Removed Stored file. ' + context.oaBytes(2e6) + ' is free again.');
 // An app that opens the file during the wait keeps it, in the existing words.
 replies['/storage/candidates'] = [{ rows: [ready], recheck_ms: 60000 }];
 await context.storageCandidates(); await settle();
 row = element('storage-models-rows').children[0];
 await row.control.children[1].dispatch('click');
 replies['/storage/remove'] = [{ outcome: 'held', holders: ['C:\\Program Files\\ComfyUI\\ComfyUI.exe'] }];
 replies['/storage/candidates'] = [{ rows: [ready], recheck_ms: 60000 }];
 replies['/storage/usage'] = [usage];
 replies['/storage/inventory'] = [inventory];
 await row.control.children[0].dispatch('click'); await settle(); await settle();
 assert.match(text('storage-models-status'), /^Used by .*, so it stays\.$/);
 // A page out of view lists nothing more.
 context.document.visibilityState = 'hidden';
 replies['/storage/candidates'] = [{ rows: [checking], recheck_ms: 31000 }];
 await context.storageCandidates(); await settle();
 assert.strictEqual(due().length, 0, 'no check while nobody looks');
 console.log('PASS storage page');
})().catch(e => { console.error(e); process.exit(1); });

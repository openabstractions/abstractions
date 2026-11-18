require('../openabstractions-flat/abstraction-identity/javascript/test/runtime-isolation.mjs');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');

const source = fs.readFileSync(__dirname + '/activity_message_loops_page.go', 'utf8');
const marker = 'const messageLoopScript = `';
const start = source.indexOf(marker) + marker.length;
const script = source.slice(start, source.indexOf('`', start));

class Node {
 constructor() { this.children = []; this.attrs = {}; this.textContent = ''; }
 append(...children) { this.children.push(...children); }
 replaceChildren(...children) { this.children = children; }
 setAttribute(name, value) { this.attrs[name] = String(value); }
}

const shell = fs.readFileSync(__dirname + '/panel_shell.go', 'utf8');
const timeStart = shell.indexOf('function oaClockText(');
const timeEnd = shell.indexOf('\n// oaShortName', timeStart);
assert(timeStart >= 0 && timeEnd > timeStart, 'shared time script exists');
const timeScript = shell.slice(timeStart, timeEnd);

const now = new Date();
const today = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 16, 40);
const older = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 3, 16, 40);

const nodes = new Map();
function el(id) {
 if (!nodes.has(id)) nodes.set(id, new Node());
 return nodes.get(id);
}

let snapshot = {
 outcome: 'page', revision: 'revision-one', replies: 6,
 pairs: [
  { id: 'first-pair', first: 'Claude', second: 'Codex', replies: null, stops: [
   { conversation: 'first-conversation', id: 'first-stop', stoppedAt: older.getTime(), firstChat: 'Release', secondChat: 'Release review' },
   { conversation: 'second-conversation', id: 'second-stop', stoppedAt: today.getTime(), firstChat: '<Plan>', secondChat: 'Prep' },
  ] },
  { id: 'other-pair', first: 'Claude', second: 'OpenCode', replies: 24, stops: [] },
 ],
};
const writes = [];
let readFixture = path => {
 assert.equal(path, '/activity/messages/loops');
 return structuredClone(snapshot);
};
const context = {
 el, Date, document: { hidden: false, createElement: () => new Node() },
 workRow: (title, caption) => Object.assign(new Node(), { title, caption, control: new Node() }),
 oaSetStatus: (id, state, text) => Object.assign(el(id), { state, textContent: text }),
 oaShowError: (id, error) => Object.assign(el(id), { state: 'error', textContent: error.message }),
 call: async (path, edit) => {
  if (edit === undefined) return readFixture(path);
  assert.equal(path, '/activity/messages/loops');
  writes.push(JSON.parse(JSON.stringify(edit)));
  if (edit.action === 'continue') {
   snapshot.pairs[0].stops = snapshot.pairs[0].stops.filter(stop => stop.id !== edit.stop);
  } else if (edit.action === 'pair') {
   snapshot.pairs.find(pair => pair.id === edit.pair).replies = edit.replies;
  } else {
   snapshot.replies = edit.replies;
  }
  snapshot.revision = 'revision-' + writes.length;
  return { outcome: 'applied' };
 },
};
vm.runInNewContext(timeScript + script, context);

(async () => {
 await context.readMessageLoopSettings();
 const global = el('message-loop-global');
 const list = el('message-loop-pairs');
 assert.equal(global.value, '6');
 assert.deepEqual(global.children.map(item => item.textContent), ['After 6 replies', 'After 12 replies', 'After 24 replies', 'Off']);
 assert.equal(list.children.length, 2);
 assert.equal(list.children[0].title, 'Claude and Codex');
 assert.equal(list.children[0].control.children[0].children[0].textContent, 'Use the setting above');
 assert.equal(list.children[1].caption, 'Working');
 assert.equal(list.children[1].control.children[0].value, '24');
 const exactStop = list.children[0].children[1];
 assert.equal(exactStop.children[0].textContent, 'Stopped a reply loop today at ' + context.oaClockText(today, false) + ' · <Plan> and Prep');
 assert.equal(list.children[0].children[0].children[0].textContent, 'Stopped a reply loop on ' + older.toLocaleDateString() + ' · Release and Release review');
 assert.equal(exactStop.children[1].textContent, 'Let it continue');
 await exactStop.children[1].onclick();
 assert.deepEqual(writes[0], { action: 'continue', conversation: 'second-conversation', stop: 'second-stop' });
 assert.equal(list.children[0].children.length, 1);

 const override = list.children[1].control.children[0];
 override.value = '';
 await override.onchange();
 assert.deepEqual(writes[1], { action: 'pair', pair: 'other-pair', replies: null, revision: 'revision-1' });
 global.value = '0';
 await global.onchange();
 assert.deepEqual(writes[2], { action: 'global', replies: 0, revision: 'revision-2' });
 assert.equal(global.value, '0');

 const path = '/activity/messages/loops';
 const base = structuredClone(snapshot);
 const stale = {...base.pairs[0], stops:[{conversation:'stale-conversation', id:'stale-stop', stoppedAt:1234}]};
 const later = {conversation:'later-conversation', id:'later-stop', stoppedAt:3600000};
 const pages = [
  [path, {...base, revision:'stale', pairs:[stale], cursor:'obsolete'}],
  [path+'?cursor=obsolete', {outcome:'gap', pairs:[]}],
  [path, {...base, pairs:[base.pairs[0]], cursor:'later%page'}],
  [path+'?cursor=later%25page', {...base, pairs:[{...base.pairs[0], stops:[later]}, base.pairs[1]]}],
 ];
 readFixture = url => {
  const [expected, result] = pages.shift();
  assert.equal(url, expected);
  return structuredClone(result);
 };
 await context.readMessageLoopSettings();
 assert.equal(pages.length, 0);
 assert.equal(list.children.length, 2);
 assert.equal(list.children[0].children.length, 2);
 assert.equal(list.children[0].children[1].children[1].textContent, 'Let it continue');
 assert.equal(el('message-loop-status').textContent, '');
 snapshot.pairs[0].stops.push(later);
 readFixture = url => {
  assert.equal(url, path);
  return structuredClone(snapshot);
 };
 await list.children[0].children[1].children[1].onclick();
 assert.deepEqual(writes[3], {action:'continue', conversation:'later-conversation', stop:'later-stop'});

 snapshot = { outcome: 'unavailable' };
 await context.readMessageLoopSettings();
 assert.equal(global.disabled, true);
 assert.equal(list.children.length, 0);
 assert.equal(el('message-loop-status').textContent, 'Reply loop settings are unavailable.');
 assert.equal(el('message-loop-controls').hidden, false);
 snapshot = { outcome: 'unsupported' };
 await context.readMessageLoopSettings();
 assert.equal(el('message-loop-controls').hidden, true);
 console.log('Message loop controls PASS');
})().catch(error => { console.error(error); process.exitCode = 1; });

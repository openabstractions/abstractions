// Run with node monitor/logs_page_test.js; no browser or service is started.
// Covers packageSaveScript (monitor/logging_package.go), the Logs page's
// Prepare debug package: a refusal from /logging/package reads as one
// sentence in the page's status line and the page stays where it is (the
// Panel has no popups and no error pages); a package arrives as a download.
require('../openabstractions-flat/abstraction-identity/javascript/test/runtime-isolation.mjs');
const fs = require('fs'), vm = require('vm'), assert = require('assert');
const go = fs.readFileSync(__dirname + '/logging_package.go', 'utf8');
const marker = 'const packageSaveScript = `';
const start = go.indexOf(marker) + marker.length;
assert(start > marker.length - 1, 'packageSaveScript not found in logging_package.go');
const script = go.slice(start, go.indexOf('`', start));

function page(reply) {
 const statuses = [], clicks = [], fetched = [];
 const context = {
  key: 'panel-key',
  location: { href: '/logs' },
  URL: { createObjectURL: () => 'blob:package', revokeObjectURL: () => {} },
  setTimeout: () => 0,
  oaSetStatus: (id, state, sentence) => statuses.push([id, state, sentence]),
  fetch: async (url, init) => { fetched.push([url, init.headers['X-Panel-Key']]); if (reply instanceof Error) throw reply; return reply },
  document: {
   createElement: (tag) => { assert.strictEqual(tag, 'a'); const a = { click() { clicks.push({ href: a.href, download: a.download }) }, remove() {} }; return a },
   body: { append() {} },
  },
 };
 vm.createContext(context);
 vm.runInContext(script, context);
 return { context, statuses, clicks, fetched };
}

function reply(status, body, headers) {
 return {
  ok: status >= 200 && status < 300, status,
  text: async () => body,
  blob: async () => ({ size: body.length }),
  headers: { get: (name) => (headers || {})[name] || null },
 };
}

(async () => {
 // 1. A refusal: one sentence in the status line, no download, no navigation.
 let p = page(reply(409, 'OpenAbstractions logging refused this window: a package covers at most 7 days.\n'));
 await p.context.oaSavePackage('logs-status', 'since=a&until=b');
 assert.deepStrictEqual(p.fetched, [['/logging/package?since=a&until=b', 'panel-key']]);
 assert.deepStrictEqual(p.statuses.at(-1), ['logs-status', 'error', 'OpenAbstractions logging refused this window: a package covers at most 7 days.']);
 assert.strictEqual(p.clicks.length, 0);
 assert.strictEqual(p.context.location.href, '/logs');

 // 2. A refusal with an empty body still reads as a sentence.
 p = page(reply(503, ''));
 await p.context.oaSavePackage('logs-status', 'q');
 assert.deepStrictEqual(p.statuses.at(-1), ['logs-status', 'error', 'OpenAbstractions logging cannot prepare a debug package now.']);

 // 3. An unreachable Panel server reads as a sentence.
 p = page(new TypeError('Failed to fetch'));
 await p.context.oaSavePackage('logs-status', 'q');
 assert.deepStrictEqual(p.statuses.at(-1), ['logs-status', 'error', 'The Panel could not reach OpenAbstractions logging.']);

 // 4. A package: a download under the name the reply suggests.
 p = page(reply(200, 'PK', { 'Content-Disposition': 'attachment; filename="oa-debug-package-20261123-120000.zip"' }));
 await p.context.oaSavePackage('logs-status', 'q');
 assert.deepStrictEqual(p.clicks, [{ href: 'blob:package', download: 'oa-debug-package-20261123-120000.zip' }]);
 assert.deepStrictEqual(p.statuses[0], ['logs-status', 'loading', 'Preparing the debug package…']);
 assert.deepStrictEqual(p.statuses.at(-1), ['logs-status', 'ok', 'The debug package is in your downloads.']);
 assert.strictEqual(p.context.location.href, '/logs');

 // 5. Both pages with a Prepare debug package button use it.
 for (const file of ['logs_page.go', 'logging_page.go']) {
  const source = fs.readFileSync(__dirname + '/' + file, 'utf8');
  assert(source.includes('oaSavePackage('), file + ' does not save through oaSavePackage');
  assert(!/location\.href\s*=\s*'\/logging\/package/.test(source), file + ' still navigates to /logging/package');
 }
 console.log('logs_page_test.js: ok');
})().catch((e) => { console.error(e); process.exit(1) });

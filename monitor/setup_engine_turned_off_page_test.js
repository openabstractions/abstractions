// An engine whose own program is present shows as installed even when no
// Setup plan selected it; held off by the operator off list, its row says
// "Turned off" (catalog_picture.go turned_off). A missing program offers the
// install tick.
require('../openabstractions-flat/abstraction-identity/javascript/test/runtime-isolation.mjs');
const assert = require('assert');
const h = require('./testdata/setup_page_test_helper.js');

async function row(adapter, readiness) {
  const catalog = JSON.parse(JSON.stringify(h.catalog));
  const engines = h.engines().map(e => e.id === 'thenoise' ? {...e, adapter, ...readiness} : e);
  const over = h.overview({engines});
  const p = await h.page(path => {
    if (path === '/registry/providers') return {Outcome: 'applied', Revision: 'next'};
    if (path === '/setup/catalog') return catalog;
    if (path === '/setup/overview') return over;
    if (path === '/setup/state') return {...h.freshState(), catalog};
    if (path === '/setup/modelhost/coding') return {status: {plan: over.coding_model, assets: []}};
    if (path === '/setup/modelhost/chat') return {available: true, feature: {installed: true}, engine: {staged: true}, pin: {}};
  });
  return p;
}

(async () => {
  const p = await row({available: true, installed: true}, {readiness_state: 'turned_off', readiness_reason: 'Turned off',
    turn_on: {name: 'picture-engine', revision: 'observed-off'}});
  const off = p.parts('thenoise');
  assert.strictEqual(off.line, 'Turned off', 'present, off-listed engine line: ' + off.line);
  assert.ok(off.box.checked, 'present engine reads as installed');
  const button = off.details.children[0].children.find(child => child.id === 'setup-turn-on-thenoise');
  assert.strictEqual(button.textContent, 'Turn on');
  assert.strictEqual(button.hidden, false);
  await button.onclick();
  assert.deepStrictEqual(p.posts('/registry/providers').map(r => r.body), [{edit: 'turn_on', name: 'picture-engine', revision: 'observed-off'}]);
  const preparing = (await row({available: true, installed: true}, {readiness_state: 'preparing', readiness_reason: 'Preparing'})).parts('thenoise');
  assert.strictEqual(preparing.line, 'Preparing');
  assert(!preparing.details.children[0].children.some(child => child.id === 'setup-turn-on-thenoise'));
  const absent = (await row({available: false, installed: false}, {})).parts('thenoise');
  assert.ok(!absent.box.checked, 'absent engine offers the install tick');
  assert.ok(!/Installed|Turned off/.test(absent.line), 'absent engine line: ' + absent.line);
})().catch(e => { console.error(e); process.exitCode = 1; });

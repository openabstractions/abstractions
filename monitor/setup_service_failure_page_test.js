// A step that stopped because OpenAbstractions could not be reached says so
// in one plain sentence chosen by the outcome's cause word; the service
// resolution chain's text decides nothing.
require('../openabstractions-flat/abstraction-identity/javascript/test/runtime-isolation.mjs');
const assert = require('assert');
const h = require('./testdata/setup_page_test_helper.js');

const raw = 'downloads are unavailable: service resolution: runtime_unavailable: abstraction.job/acceptance@1 (capability abstraction.job) at the installed runtime: bootstrap: multiple runtime installations require explicit selection';
const twice = 'OpenAbstractions is installed twice on this PC. Remove one copy in Windows Settings, then retry.';
const down = 'OpenAbstractions isn\'t running right now. Try again in a moment.';

(async () => {
  const catalog = JSON.parse(JSON.stringify(h.catalog));
  const over = h.ownerOverview({});
  const p = await h.page((path, body) => {
    if (path === '/setup/catalog') return catalog;
    if (path === '/setup/overview') return over;
    if (path === '/setup/state') return h.ownerState({catalog});
    if (path === '/setup/modelhost/coding') return {status: {plan: over.coding_model, assets: []}};
    if (path === '/setup/modelhost/chat') return {available: true, feature: {installed: true}, engine: {staged: true}, pin: {}};
    if (path === '/setup/install') return {current_catalog: true, approved: false, install: {}};
  });
  assert.strictEqual(p.context.setupReason('service resolution: runtime_unavailable: dial: refused', 'runtime_unavailable'), down);
  assert.strictEqual(p.context.setupReason(raw, 'runtime_twice'), twice);
  assert.notStrictEqual(p.context.setupReason(raw), twice, 'text alone carries no cause');
  console.log('setup service failure page: ok');
})().catch(error => { console.error(error); process.exitCode = 1; });

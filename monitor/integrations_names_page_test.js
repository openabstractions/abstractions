// Run by TestIntegrationWriterNamesShowEachAppOnce with a JSON file: the
// served /setup/integrations reply. Catalog lists each integration once.
// `node --test monitor/*_page_test.js` runs every page test without
// arguments; there this file reports itself skipped, because the served reply
// it reads comes from the Go test's handler.
require('../openabstractions-flat/abstraction-identity/javascript/test/runtime-isolation.mjs');
if (process.argv.length < 3) {
  require('node:test').test('integration names on Catalog', {skip: 'run by TestIntegrationWriterNamesShowEachAppOnce (monitor), which serves the reply this test reads'});
  return;
}
const fs = require('fs'), assert = require('assert'), vm = require('./panel_record_test_helper.js').vm;
const h = require('./testdata/setup_page_test_helper.js');

const fixture = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
const integrations = fixture.integrations.integrations;

(async () => {
  // Catalog.
  const over = h.ownerOverview({integrations});
  const p = await h.page(path => {
    if (path === '/setup/catalog') return h.catalog;
    if (path === '/setup/overview') return over;
    if (path === '/setup/state') return h.ownerState();
    if (path === '/setup/modelhost/coding') return {status: {plan: over.coding_model, assets: []}};
    if (path === '/setup/modelhost/chat') return {available: true, feature: {installed: true}, engine: {staged: true}, pin: {}};
    if (path === '/setup/install') return {current_catalog: true, approved: false, install: {}};
    if (path === '/setup/plan') return h.planFor({selected: []}, ['pytorch-engine', 'example-engine']);
  });
  const titles = p.get('setup-app-rows').children.map(r => r.children[0].children[1].children[0].textContent);
  assert.deepStrictEqual(titles, ['Claude', 'Codex', 'OpenCode'], 'Catalog lists each integration once');
  console.log('PASS: the writers\' registered names show each integration once on Catalog');
})().catch(error => { console.error(error); process.exitCode = 1; });

// Run with node monitor/integrations_page_test.js. Catalog lists every
// integration (OpenCode, Claude, Codex) as one row of the same
// shape in each state (setup_integrations.go).
require('../openabstractions-flat/abstraction-identity/javascript/test/runtime-isolation.mjs');
const fs = require('fs'), assert = require('assert'), vm = require('./panel_record_test_helper.js').vm;
const h = require('./testdata/setup_page_test_helper.js');
const {assertPanelRules} = require('./static/panel_rules.js');
const {allowlistedClasses} = require('./panel_fake_dom_test_helper.js');

const ids = ['opencode', 'claude', 'codex'];
const titles = {opencode: 'OpenCode', claude: 'Claude Code', codex: 'Codex'};
const downloads = {opencode: 'https://opencode.ai/download',
  claude: 'https://claude.com/download', codex: 'https://chatgpt.com/download/'};
// integration is one overview row as setupIntegrations writes it.
function integration(id, state) {
  const installed = state !== 'get', connected = state === 'open' || state === 'manage';
  const row = {id, title: titles[id], caption: 'Coding assistant', state, installed, connected, page: '/connections/' + id};
  row.download = downloads[id];
  row.registrations = ['oa-' + id + '-integration'];
  return row;
}
const visibleButtons = row => row.children[0].children.filter(n => n.tagName === 'BUTTON' && !n.hidden);

async function catalogPage(states, extra = {}, reply = () => undefined) {
  const over = h.ownerOverview({
    integrations: ids.map(id => integration(id, states[id])), ...extra});
  const opened = [];
  const p = await h.page(path => {
    if (path === '/setup/catalog') return h.catalog;
    if (path === '/setup/overview') return over;
    if (path === '/setup/state') return h.ownerState();
    if (path === '/setup/modelhost/coding') return {status: {plan: over.coding_model, assets: []}};
    if (path === '/setup/modelhost/chat') return {available: true, feature: {installed: true}, engine: {staged: true}, pin: {}};
    if (path === '/setup/install') return {current_catalog: true, approved: false, install: {}};
    if (path === '/setup/plan') return h.planFor({selected: []}, ['pytorch-engine', 'example-engine']);
    return reply(path);
  }, {open: (url, target) => opened.push([url, target])});
  return {p, opened};
}

const wantCatalog = {
  opencode: {get: 'Get OpenCode', connect: 'Connect', manage: 'Manage'},
  claude: {get: 'Get Claude Code', connect: 'Connect', manage: 'Manage'},
  codex: {get: 'Get Codex', connect: 'Connect', manage: 'Manage'},
};
const states4 = ['get', 'connect', 'open', 'manage'];

(async () => {
  // --- Catalog: every integration, each state, one row shape. ---
  for (const state of states4) {
    const states = {};
    for (const id of ids) states[id] = wantCatalog[id][state] ? state : 'connect';
    const {p, opened} = await catalogPage(states);
    assert.deepStrictEqual(p.rowIDs('setup-app-rows'), ids.map(id => 'setup-row-' + id), state + ': Catalog lists every integration');
    for (const id of ids) {
      const parts = p.parts(id), buttons = visibleButtons(parts.details), want = wantCatalog[id][states[id]];
      assert.strictEqual(parts.box, null, id + ' has no tick');
      assert.strictEqual(parts.title, titles[id]);
      assert.ok(parts.caption, id + ' has a caption');
      assert.ok(parts.line, id + ' says its state');
      assert.deepStrictEqual(buttons.map(b => b.textContent), [want], id + ' ' + states[id] + ': one state button');
      assert.strictEqual(buttons[0].disabled, false, id + ': the state button acts; the line says the state');
      assert(!/[0-9a-f]{32}|\\|oa-[a-z]+-integration/.test(h.allText(parts.details.children[0])), id + ': no identifier in the row');
    }
    // Each button runs the integration's existing flow.
    for (const id of ['claude', 'codex', 'opencode']) {
      const button = visibleButtons(p.parts(id).details)[0];
      if (states[id] === 'connect' || states[id] === 'manage') {
        await button.onclick({preventDefault() {}});
        assert.strictEqual(p.context.location.href, '/connections/' + id + '?k=panel-key', id + ': ' + states[id] + ' opens its connection page');
      }
      if (states[id] === 'get') {
        await button.onclick({preventDefault() {}});
        assert.deepStrictEqual(opened.at(-1), [downloads[id], '_blank'], 'Get opens the publisher download page for ' + id);
      }
    }
    assert(!p.posts('/setup/plan').some(r => (r.body.selected || []).some(x => ['claude', 'codex', 'opencode'].includes(x))), 'an integration row never enters a package plan');
    assertPanelRules({tagName: 'MAIN', children: [{tagName: 'SECTION', children: [p.get('setup-app-rows')]}]}, 'Catalog ' + state, {naming: true, allowClasses: allowlistedClasses('setup')});
  }
  // OpenCode is one integration row like the others.
  {
    const {p} = await catalogPage({comfyui: 'get', opencode: 'get', claude: 'connect', codex: 'manage'});
    assert.deepStrictEqual(p.rowIDs('setup-app-rows'), ids.map(id => 'setup-row-' + id));
    assert.strictEqual(p.parts('opencode').line, 'Not installed');
    assert.deepStrictEqual(visibleButtons(p.parts('opencode').details).map(b => b.textContent), ['Get OpenCode']);
    // A connected agent's details open its connection settings.
    const link = p.parts('codex').body.children[0].children[1].children[0];
    assert.strictEqual(link.textContent, 'Connection settings');
    assert.strictEqual(link.href, '/connections/codex?k=panel-key');
  }
  // A failed connection attempt shows on the Catalog row as Needs attention
  // with its reason, in place of a plain Not connected (agent-ux 2026-11-22).
  {
    const sentence = 'Connecting Claude needs the installed OpenAbstractions.';
    const {p} = await catalogPage({comfyui: 'get', opencode: 'get', claude: 'connect', codex: 'connect'}, {integrations: ids.map(id => id === 'claude' ? {...integration(id, 'connect'), attention: sentence} : integration(id, id === 'claude' || id === 'codex' ? 'connect' : 'get'))});
    assert.strictEqual(p.parts('claude').line, 'Needs attention · ' + sentence);
    assert.deepStrictEqual(visibleButtons(p.parts('claude').details).map(b => b.textContent), ['Connect'], 'Connect opens the page that says what to do');
    assert.notStrictEqual(p.parts('codex').line, p.parts('claude').line, 'an agent without a failure keeps its own line');
  }
  console.log('PASS: Catalog lists OpenCode, Claude and Codex in one row shape in every state');

  // A failed connection shows in the Catalog's words.
  {
    const sentence = 'Connecting Claude needs the installed OpenAbstractions.';
    const list = ids.map(id => id === 'claude' ? {...integration(id, 'connect'), attention: sentence} : integration(id, 'manage'));
    const {p} = await catalogPage({comfyui: 'get', opencode: 'get', claude: 'connect', codex: 'connect'}, {integrations: list});
    assert.strictEqual(p.parts('claude').line, 'Needs attention · ' + sentence);
  }
  console.log('PASS: Catalog says a failed connection in its own words');
})().catch(error => { console.error(error); process.exitCode = 1; });

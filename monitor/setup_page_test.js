// Run with node monitor/setup_page_test.js. The one button's work on the
// Setup page (architect rulings 2026-11-08 and 2026-11-09): the click
// approves the summary's plan and its picture models together;
// every later step runs on its own and shows its progress on the row it
// changes; a failure names its row in one sentence with Try again, the raw
// error going to the log; an unfinished install shows as stopped when the
// page opens and continues only on the person's Install (owner, 2026-11-09).
require('../openabstractions-flat/abstraction-identity/javascript/test/runtime-isolation.mjs');
const assert = require('assert');
const h = require('./testdata/setup_page_test_helper.js');
const panelRules = require('./static/panel_rules.js');
const {allowlistedClasses} = require('./panel_fake_dom_test_helper.js');
const {GB} = h;
let done = false;
process.on('exit', c => { if (!c && !done) { console.error('setup page: did not finish'); process.exitCode = 1; } });
assert.deepStrictEqual(allowlistedClasses('setup'), [], 'Setup has no allowlisted page-local class');

// server is an in-memory Setup service for the owner's computer: the
// packages are installed, the picture model is prepared by its model
// endpoints, and every call is recorded. s.over changes the overview a test
// reads next.
function server(options = {}) {
  const s = {state: h.ownerState(), record: null, configured: new Set(), approved: new Set(), assets: {}, calls: [], over: {}};
  const modelReply = () => {
    const status = id => s.approved.has(id) ? {approved: true, provider_configured: s.configured.has(id), ready: s.configured.has(id), assets: [{id: 'main', phase: s.assets[id] || 'pending'}]} : {approved: false, assets: []};
    return {engine: 'pytorch', enabled: true, available: true, setup_plan_id: s.state.plan.id, plan: {id: 'klein-compact'}, status: status('klein-compact'), choice_status: {'klein-full': status('klein-full')}};
  };
  s.handle = (path, body) => {
    s.calls.push(path + (body ? ' ' + JSON.stringify(body) : ''));
    if (path === '/setup/catalog') return h.catalog;
    if (path === '/setup/state') return s.state;
    if (path === '/setup/overview') return h.ownerOverview({...(options.overview || {}), ...s.over});
    if (path.startsWith('/setup/feature')) return {installed: true, available: true};
    if (path === '/setup/modelhost/coding') return {status: {plan: h.overview().coding_model, assets: []}};
    if (path === '/setup/modelhost/chat') return {available: true, feature: {installed: true}, engine: {staged: true}, pin: {}};
    if (path === '/setup/plan') return h.planFor(body, ['pytorch-engine', 'thenoise-engine']);
    if (path === '/setup/install' && !body) return {...s.state, install: s.record || {}, model_engine: 'pytorch'};
    if (path === '/setup/install') { s.record = {plan_id: body.plan_id, model_plan_id: body.model_plan_id, picture_model_plan_ids: body.picture_model_plan_ids.filter(id => id !== body.model_plan_id), rules: [{action: 'a', resource: 'r'}]}; s.state = {...s.state, plan: {...s.state.plan, id: body.plan_id, selected: body.selected}}; return {...s.state, install: s.record, model_engine: 'pytorch'}; }
    if (path === '/setup/advance-next') return {...s.state, advanced: ''};
    if (path.startsWith('/setup/model?')) return modelReply();
    if (path === '/setup/model/start') { if (options.startFails) return new Error('model start: open C:\\Users\\x\\journal.json: access denied'); s.approved.add(body.plan_id); return modelReply(); }
    if (path === '/setup/model/advance') { s.assets[body.plan_id] = 'verified'; return modelReply(); }
    if (path === '/setup/model/configure') { s.configured.add(body.plan_id); return modelReply(); }
    if (path === '/setup/settle-removal') { s.state = {...s.state, components: s.state.components.map(r => r.id === body.component_id ? {...r, effect: {...r.effect, phase: 'installed', removing: false}} : r)}; return s.state; }
    if (path === '/setup/step') return {ready: true, action: 'Check'};
    if (path === '/setup/install/cancel') { s.record = {...s.record, cancelled: true}; return {}; }
    if (path === '/setup/install/continue') { if (!s.record || body.setup_plan_id !== s.record.plan_id) return new Error('the approved installation changed'); const {interrupted, failure, ...rest} = s.record; s.record = rest; return {...s.state, install: s.record, model_engine: 'pytorch'}; }
    if (path === '/setup/install/failed') { const {setup_plan_id, ...failure} = body; s.record = {...s.record, failure}; return s.record; }
    return undefined;
  };
  return s;
}

const press = async (button) => { await button.onclick({preventDefault() {}}); for (let i = 0; i < 3; i++) await h.settled(); };
const rulesHold = p => { const root = h.node('main'); root.children = h.lists.map(id => { const section = h.node('section'); section.children = [p.get(id)]; return section; }).concat([p.get('setup-summary-row')]); panelRules.assertPanelRules(root, 'Setup', {allowClasses: []}); };
const later = ms => new Date(Date.now() + ms).toISOString();

(async () => {
  // One click: the owner's computer gets two picture models; the steps run
  // in order with no further click and end in the result sentence.
  {
    const s = server();
    const p = await h.page(s.handle);
    await p.tick('model:klein-compact');
    await p.tick('model:klein-full');
    assert.strictEqual(p.parts('pytorch').box.getAttribute('aria-label'), 'Diffusers', 'each checkbox is named by its row title');
    assert.strictEqual(p.summary().button, 'Install');
    await p.click();
    for (let i = 0; i < 5; i++) await h.settled();
    const install = p.posts('/setup/install').at(-1).body;
    assert.deepStrictEqual(install, {selected: ['pytorch', 'thenoise'], coding_model_plan_id: '', picture_model_plan_ids: ['klein-compact', 'klein-full'], plan_id: 'plan-pytorch-thenoise', model_plan_id: 'klein-compact', confirm: true},
      'the click approves the summary: its plan and both models');
    const starts = p.posts('/setup/model/start').map(r => r.body.plan_id);
    assert.deepStrictEqual(starts, ['klein-compact', 'klein-full'], 'each ticked model is prepared, the recommended one first');
    assert.deepStrictEqual(p.posts('/setup/model/configure').map(r => r.body.plan_id), ['klein-compact', 'klein-full']);
    assert.strictEqual(p.summary().sentence, 'Changes applied.');
    assert.strictEqual(p.summary().button, '');
    // Every rule, the class contract included, on the rendered rows.
    rulesHold(p);
  }

  // A step that fails names its row: one sentence on the summary and the
  // row, the raw error in the log only; Try again resumes.
  {
    const s = server({startFails: true});
    const p = await h.page(s.handle);
    await p.tick('model:klein-compact');
    await p.click();
    for (let i = 0; i < 5; i++) await h.settled();
    assert.deepStrictEqual(p.summary(), {sentence: 'FLUX.2 Klein 4B compact did not install.', facts: '', button: 'Try again', disabled: false});
    assert.strictEqual(p.parts('model:klein-compact').line, 'The download stopped.');
    assert.strictEqual(p.parts('model:klein-compact').lineState, 'error');
    const notice = p.notices.find(n => n.kind === 'failed');
    assert(notice && notice.detail.includes('access denied'), 'the raw error is logged');
    for (const id of ['model:klein-compact', 'pytorch']) assert(!p.parts(id).line.includes('\\'), 'no raw error text on a row');
    // The install record keeps the failed component and its reason, so a
    // reloaded page names them again instead of a bare "stopped".
    const kept = p.posts('/setup/install/failed').map(r => r.body);
    assert.strictEqual(kept.length, 1);
    assert.strictEqual(kept[0].component, 'model:klein-compact');
    assert.strictEqual(kept[0].sentence, 'FLUX.2 Klein 4B compact did not install.');
    assert(kept[0].detail.includes('access denied'));
    const reloaded = await h.page(s.handle);
    for (let i = 0; i < 5; i++) await h.settled();
    assert.strictEqual(reloaded.summary().sentence, 'FLUX.2 Klein 4B compact did not install.', 'the reason survives a reload');
    assert.strictEqual(reloaded.summary().button, 'Install');
  }

  // Owner, 2026-11-09: after an update the page opens on the install the
  // update stopped. It starts nothing; Install continues the same approval
  // and its verified file is prepared with no second download.
  {
    const s = server();
    s.record = {plan_id: 'plan-owner', model_plan_id: 'klein-compact', picture_model_plan_ids: [], rules: [{action: 'a', resource: 'r'}], interrupted: 'update'};
    s.approved.add('klein-compact'); s.assets['klein-compact'] = 'verified';
    const p = await h.page(s.handle);
    for (let i = 0; i < 5; i++) await h.settled();
    const work = ['/setup/install', '/setup/install/continue', '/setup/advance-next', '/setup/model/start', '/setup/model/advance', '/setup/model/configure', '/setup/retry', '/setup/recover'];
    for (const path of work) assert.strictEqual(p.posts(path).length, 0, 'opening the page posts nothing to ' + path);
    assert.deepStrictEqual(p.summary(), {sentence: 'Finish installing FLUX.2 Klein 4B compact.', facts: 'Downloaded model files are kept.', button: 'Install', disabled: false});
    assert.strictEqual(p.parts('model:klein-compact').line, 'Stopped');
    assert.strictEqual(p.parts('model:klein-compact').bar.hidden, true, 'a stopped row shows no progress bar');
    await p.click();
    for (let i = 0; i < 5; i++) await h.settled();
    assert.deepStrictEqual(p.posts('/setup/install/continue').map(r => r.body), [{setup_plan_id: 'plan-owner'}], 'Install continues the stopped approval');
    assert.strictEqual(p.posts('/setup/install').length, 0, 'no second approval');
    assert.strictEqual(p.posts('/setup/model/start').length + p.posts('/setup/model/advance').length, 0, 'the verified file is not downloaded again');
    assert.deepStrictEqual(p.posts('/setup/model/configure').map(r => r.body.plan_id), ['klein-compact']);
    assert.strictEqual(p.summary().sentence, 'Changes applied.');
  }

  // A page closed during the install opens on the same stopped install,
  // in its own words.
  {
    const s = server();
    s.record = {plan_id: 'plan-owner', model_plan_id: 'klein-compact', picture_model_plan_ids: [], rules: [{action: 'a', resource: 'r'}]};
    const p = await h.page(s.handle);
    for (let i = 0; i < 5; i++) await h.settled();
    assert.strictEqual(p.summary().sentence, 'Finish installing FLUX.2 Klein 4B compact.');
    assert.strictEqual(p.summary().button, 'Install');
    assert.strictEqual(p.posts('/setup/model/start').length, 0, 'opening the page starts nothing');
  }

  // A finished install's record does not resume: the page arrives idle.
  {
    const s = server({overview: {picture_models: [{...h.compact(), prepared: true}, h.full()]}});
    s.record = {plan_id: 'plan-owner', model_plan_id: 'klein-compact', picture_model_plan_ids: [], rules: [{action: 'a', resource: 'r'}], granted: true};
    const p = await h.page(s.handle);
    assert.strictEqual(p.posts('/setup/model/start').length, 0);
    assert.strictEqual(p.summary().sentence, 'Tick to install. Clear a tick to remove.');
  }

  // Install leaves an interrupted Diffusers package as it was if settling
  // its existing marker refuses.
  for (const phase of ['staged', 'checked']) {
    {
      const overview = h.ownerOverview();
      delete overview.engines.find(engine => engine.id === 'pytorch').can_remove;
      const s = server({overview});
      s.state = h.ownerState({
        components: [{id: 'pytorch-engine', effect: {phase, removing: true, revision: 3, component_root_key: 'fixture-root'}}],
      });
      s.handle = (original => (path, body) => {
        if (path === '/setup/settle-removal') return new Error('The interrupted marker could not be settled.');
        return original(path, body);
      })(s.handle);
      const p = await h.page(s.handle);
      assert.strictEqual(p.summary().button, 'Install');
      assert.strictEqual(p.posts('/setup/settle-removal').length, 0, 'opening Setup settles nothing');
      await p.click();
      assert.deepStrictEqual(p.posts('/setup/settle-removal').map(request => request.body),
        [{component_id: 'pytorch-engine', plan_id: 'plan-owner'}]);
      for (const path of ['/setup/engine/remove', '/setup/install', '/setup/install/continue',
        '/setup/install/grants', '/setup/retry', '/setup/recover', '/setup/step', '/setup/advance-next']) {
        assert.strictEqual(p.posts(path).length, 0, path + ' reached past the refused settle');
      }
      assert.deepStrictEqual(s.state.components[0].effect,
        {phase, removing: true, revision: 3, component_root_key: 'fixture-root'});
      assert(!/was removed|\bReady\b|Changes applied/.test(p.summary().sentence), p.summary().sentence);
    }
  }

  // Journey suite, 2026-11-10: an engine removal refused because another
  // step runs shows that step with its progress and no failure.
  const busyStep = () => { const now = new Date().toISOString(); return {'pytorch-engine': {kind: '', started_at: now, deadline: later(7200000), done: 4000, total: 39200, progress_at: now, cancellable: true, step_id: 'step-first'}}; };
  const busyError = actions => new Error(JSON.stringify({error: 'Another Catalog step is running.', busy: true, actions, outcomes: {}}));
  const busyRemove = async () => {
    const s = server();
    s.handle = (orig => (path, body) => {
      if (path === '/setup/engine/remove') { s.calls.push(path); const actions = busyStep(); s.state = {...s.state, actions}; return busyError(actions); }
      return orig(path, body);
    })(s.handle);
    const p = await h.page(s.handle);
    await p.tick('thenoise', false);
    await p.click();
    for (let i = 0; i < 3; i++) await h.settled();
    return {s, p};
  };
  {
    const {p} = await busyRemove();
    assert.strictEqual(p.posts('/setup/engine/remove').length, 1);
    assert.deepStrictEqual(p.summary(), {sentence: 'Installing Diffusers…', facts: '4,000 of 39,200 files checked.', button: 'Cancel', disabled: false});
  }
  // Ticks changed while a refused removal waits drop the old click.
  {
    const {s, p} = await busyRemove();
    await p.tick('thenoise', true);
    const {actions, ...rest} = s.state;
    s.state = rest;
    await p.runTimers();
    for (let i = 0; i < 3; i++) await h.settled();
    assert.strictEqual(p.posts('/setup/engine/remove').length, 1, 'no second Remove');
    assert.strictEqual(p.posts('/setup/install').length, 0, 'no install');
  }
  // A busy Install shows the running step and says to apply again.
  {
    const s = server();
    s.handle = (orig => (path, body) => {
      if (path === '/setup/install' && body) { const actions = busyStep(); s.state = {...s.state, actions}; return busyError(actions); }
      return orig(path, body);
    })(s.handle);
    const p = await h.page(s.handle);
    await p.tick('model:klein-full');
    await p.click();
    for (let i = 0; i < 5; i++) await h.settled();
    assert.deepStrictEqual(p.summary(), {sentence: 'Installing Diffusers…', facts: '4,000 of 39,200 files checked. Apply again when it finishes.', button: 'Cancel', disabled: false});
  }

  // A step Cancel cannot stop shows no Cancel.
  {
    const s = server();
    const now = new Date().toISOString();
    s.state = h.ownerState({actions: {'pytorch-engine': {kind: '', started_at: now, deadline: later(600000)}}});
    const p = await h.page(s.handle);
    const {disabled, ...shown} = p.summary();
    assert.deepStrictEqual(shown, {sentence: 'Installing Diffusers…', facts: '', button: ''});
  }

  // R19 render check, 2026-11-09: the update also changed the catalogue,
  // so the install the earlier release approved is no current plan. It
  // still opens stopped with its own ticks; Install settles its unfinished
  // rows and plans the same ticks against this release. A plan the earlier
  // approval covers installs at once; one that adds a package waits for
  // the person's Install on its ordinary summary, with the ticks kept.
  const earlier = (adds) => {
    const s = server();
    const r18 = {id: 'plan-r18', selected: ['pytorch', 'thenoise'], components: h.catalog.components.filter(c => ['pytorch-engine', 'thenoise-engine'].includes(c.id))};
    s.state = {approved: false, current_catalog: false, catalog: h.catalog, plan: r18,
      components: [h.installedRow('pytorch-engine'), {id: 'thenoise-engine', effect: {phase: 'requested'}}]};
    s.record = {plan_id: 'plan-r18', model_plan_id: 'klein-compact', picture_model_plan_ids: [], rules: [], interrupted: 'update'};
    s.handle = (orig => (path, body) => {
      if (path === '/setup/recover') { s.state = {...s.state, components: s.state.components.map(c => c.id === body.component_id ? {...c, effect: {phase: 'failed'}} : c)}; return s.state; }
      if (path === '/setup/plan') return h.planFor(body, ['pytorch-engine'], {components: [...r18.components, ...adds.map(id => ({id}))]});
      if (path === '/setup/install' && body) { const reply = orig(path, body); s.state = {...s.state, approved: true, current_catalog: true, components: s.state.components.map(c => ({...c, effect: {phase: 'installed'}}))}; return {...reply, ...s.state}; }
      return orig(path, body);
    })(s.handle);
    return s;
  };
  {
    const s = earlier([]);
    const p = await h.page(s.handle);
    for (let i = 0; i < 5; i++) await h.settled();
    for (const path of ['/setup/install', '/setup/recover', '/setup/model/start']) assert.strictEqual(p.posts(path).length, 0, 'opening the page posts nothing to ' + path);
    assert.deepStrictEqual(p.summary(), {sentence: 'Finish installing FLUX.2 Klein 4B compact and TheNoise.', facts: '9.37 GB download · needs 12.5 GB · 400 GB free on C: · Downloaded model files are kept.', button: 'Install', disabled: false});
    assert.strictEqual(p.parts('thenoise').box.checked, true, 'the earlier ticks arrive ticked');
    assert.strictEqual(p.parts('thenoise').line, 'Stopped');
    assert.strictEqual(p.parts('model:klein-compact').line, 'Stopped');
    await p.click();
    for (let i = 0; i < 5; i++) await h.settled();
    // Setup keeps TheNoise's earlier files and never recovers its row (a5bf6dda3d).
    assert.deepStrictEqual(p.posts('/setup/recover').map(r => r.body.component_id), [], 'the earlier TheNoise row is kept, not recovered');
    const install = p.posts('/setup/install').map(r => r.body);
    assert.strictEqual(install.length, 1, 'a covered plan installs with the one press');
    assert.deepStrictEqual([install[0].plan_id, install[0].model_plan_id, install[0].selected], ['plan-pytorch-thenoise', 'klein-compact', ['pytorch', 'thenoise']]);
    assert.strictEqual(p.summary().sentence, 'Changes applied.');
  }
  {
    const s = earlier(['lemonade-engine']);
    const p = await h.page(s.handle);
    for (let i = 0; i < 5; i++) await h.settled();
    await p.click();
    for (let i = 0; i < 5; i++) await h.settled();
    assert.strictEqual(p.posts('/setup/install').length, 0, 'a plan with a package the earlier approval lacks waits for the person');
    assert.strictEqual(p.summary().button, 'Install');
    assert.match(p.summary().sentence, /^Adds /, p.summary().sentence);
    assert.strictEqual(p.parts('thenoise').box.checked, true, 'the ticks are kept');
    assert.strictEqual(p.parts('model:klein-compact').box.checked, true, 'the model tick is kept');
    await p.click();
    for (let i = 0; i < 5; i++) await h.settled();
    assert.strictEqual(p.posts('/setup/install').length, 1, 'the person\'s Install approves the new plan');
  }

  // Review B1 with the owner's R27 report (2026-11-11): a package this
  // release pins at another version brings its own size, so the stopped
  // banner shows this release's plan sizes from the start, and the one
  // click on that banner approves exactly that plan. A plan that changes
  // after the banner was drawn waits for the person.
  {
    const s = earlier([]);
    s.handle = (orig => (path, body) => {
      const reply = orig(path, body);
      if (path === '/setup/plan') reply.components = reply.components.map(c => c.id === 'pytorch-engine' ? {...c, artifact: {...c.artifact, version: '2.12.0', sha256: 'd'.repeat(64)}} : c);
      return reply;
    })(s.handle);
    const p = await h.page(s.handle);
    for (let i = 0; i < 5; i++) await h.settled();
    assert.strictEqual(p.summary().sentence, 'Finish installing FLUX.2 Klein 4B compact and TheNoise.');
    await p.click();
    for (let i = 0; i < 5; i++) await h.settled();
    assert.strictEqual(p.posts('/setup/install').length, 1, 'one click starts the new pin the banner showed');
  }
  {
    const s = earlier([]);
    let pinned = false;
    s.handle = (orig => (path, body) => {
      const reply = orig(path, body);
      if (path === '/setup/plan' && pinned) reply.components = reply.components.map(c => c.id === 'pytorch-engine' ? {...c, artifact: {...c.artifact, version: '2.12.0', sha256: 'd'.repeat(64)}} : c);
      return reply;
    })(s.handle);
    const p = await h.page(s.handle);
    for (let i = 0; i < 5; i++) await h.settled();
    pinned = true;
    await p.click();
    for (let i = 0; i < 5; i++) await h.settled();
    assert.strictEqual(p.posts('/setup/install').length, 0, 'a pin that changed after the banner waits for the person');
    assert.match(p.summary().sentence, /^Adds /, p.summary().sentence);
    assert.strictEqual(p.parts('thenoise').box.checked, true, 'the ticks are kept');
  }

  // A step still waiting continues on its timer; Cancel records the cancel
  // and the page leaves the work.
  {
    const s = server();
    s.handle = (orig => (path, body) => path === '/setup/model/advance' ? (s.calls.push(path), {engine: 'pytorch', plan: {id: 'klein-compact'}, status: {approved: true, assets: [{id: 'main', phase: 'requested', transfer: {state: 'running', done: 2 * GB, total: 8.27 * GB}}]}, choice_status: {}}) : orig(path, body))(s.handle);
    const p = await h.page(s.handle);
    await p.tick('model:klein-compact');
    await p.click();
    for (let i = 0; i < 5; i++) await h.settled();
    assert.strictEqual(p.summary().button, 'Cancel');
    assert.match(p.summary().sentence, /^Installing 1 of 1\. Keep this page open\.$/);
    assert.strictEqual(p.parts('model:klein-compact').line, 'Downloading · 2 of 8.27 GB');
    assert.strictEqual(p.parts('model:klein-compact').bar.hidden, false);
    await p.click();
    assert(p.posts('/setup/install/cancel').length === 1, 'Cancel is recorded');
    assert.notStrictEqual(p.summary().button, 'Cancel');
  }

  // The stall clock reads bytes (R17: a 3.8 GB file took five minutes): a
  // download receiving bytes for twelve minutes keeps going; five minutes
  // with no byte, phase or job-state change ends on the model's row.
  {
    let now = Date.parse('2026-11-09T12:00:00Z'), bytes = 0;
    class FakeDate extends Date { static now() { return now; } }
    const s = server();
    const running = () => ({engine: 'pytorch', plan: {id: 'klein-compact'}, choice_status: {},
      status: {approved: true, assets: [{id: 'main', phase: 'requested', transfer: {state: 'running', done: bytes, total: 8.27 * GB}}]}});
    s.handle = (orig => (path, body) => path === '/setup/model/advance' || path.startsWith('/setup/model?') ? running() : orig(path, body))(s.handle);
    const p = await h.page(s.handle, {Date: FakeDate});
    await p.tick('model:klein-compact');
    await p.click();
    for (let i = 0; i < 5; i++) await h.settled();
    const pass = async () => { const drive = p.timers.filter(fn => String(fn).includes('setupInstallDrive')).at(-1); assert(drive, 'the install keeps polling'); p.timers.length = 0; drive(); for (let i = 0; i < 5; i++) await h.settled(); };
    for (let i = 1; i <= 3; i++) { now += 240000; bytes = i * GB; await pass(); }
    assert.strictEqual(p.summary().button, 'Cancel', 'a download receiving bytes is no stall');
    assert.strictEqual(p.parts('model:klein-compact').line, 'Downloading · 3 of 8.27 GB');
    now += 240000; await pass(); now += 120000; await pass();
    assert.strictEqual(p.summary().sentence, 'FLUX.2 Klein 4B compact did not install.', 'the stall names the model; the installed engines are no failure');
    assert.strictEqual(p.parts('model:klein-compact').line, 'The download stopped making progress.');
    assert(p.notices.some(n => n.kind === 'stalled'), 'the stall is logged');
  }

  // The owner's compact Klein on 2026-11-09: every file verified,
  // provider_configuring left set by an ended preparation, not configured.
  // The step asks the service to configure; the service resolves the stale
  // marker under its operation lock and prepares the model.
  const preparing = s => ({engine: 'pytorch', enabled: true, setup_plan_id: s.state.plan.id, plan: {id: 'klein-compact'}, choice_status: {},
    status: {approved: true, provider_configuring: true, provider_configured: false, assets: [{id: 'main', phase: 'verified', transfer: {state: 'complete', done: 8.27 * GB, total: 8.27 * GB}}]}});
  // Prepared files on arrival are still retained when the runtime cannot
  // prove their current use. Reading that diagnosis must start no work.
  {
    const observation = {readiness_state: 'could_not_check', readiness_reason: 'Current model files and route are unverified.'};
    const over = h.ownerOverview();
    over.picture_models = [{...h.compact(), prepared: true, ...observation}, h.full()];
    over.engines = over.engines.map(engine => engine.id === 'pytorch' ? {...engine, ...observation} : engine);
    const s = server({overview: over});
    const p = await h.page(s.handle);
    for (const id of ['pytorch', 'model:klein-compact']) {
      assert.strictEqual(p.parts(id).line, "Couldn't check");
      assert.strictEqual(p.parts(id).bar.hidden, true);
      assert(h.allText(p.parts(id).body).includes('Error: ' + observation.readiness_reason));
    }
    assert.strictEqual(p.requests.filter(r => r.body).length, 0, 'Catalog observation does not retry or download');
  }
  {
    const s = server();
    let prepared = false;
    const configured = () => { const r = preparing(s); r.status = {...r.status, provider_configuring: false, provider_configured: true, ready: true}; return r; };
    s.handle = (orig => (path, body) => {
      if (path === '/setup/model/configure') { prepared = true; return configured(); }
      if (path === '/setup/model/start' || path.startsWith('/setup/model?')) return prepared ? configured() : preparing(s);
      return orig(path, body);
    })(s.handle);
    const p = await h.page(s.handle);
    await p.tick('model:klein-compact');
    await p.click();
    for (let i = 0; i < 5; i++) await h.settled();
    assert.deepStrictEqual(p.posts('/setup/model/configure').map(r => r.body.plan_id), ['klein-compact'], 'a stale preparation is configured again');
    assert.strictEqual(p.summary().sentence, 'Changes applied.', 'the install finishes');
  }

  // Catalog keeps the model pending until the runtime recognises its provider.
  // A configured but unready model is observed again without replaying Configure.
  {
    const s = server();
    let prepared = false, ready = false;
    const configured = (default_pending = false) => {
      const r = preparing(s);
      r.default_pending = default_pending;
      r.status = {...r.status, provider_configuring: false, provider_configured: true, ready,
        readiness_state: ready ? '' : 'starting', readiness_reason: ready ? '' : 'Waiting for the picture provider to become ready'};
      return r;
    };
    s.handle = (orig => (path, body) => {
      if (path === '/setup/model/configure') { prepared = true; return configured(); }
      if (path === '/setup/model/reconcile') return configured();
      if (path === '/setup/model/start' || path.startsWith('/setup/model?')) return prepared ? configured(true) : preparing(s);
      return orig(path, body);
    })(s.handle);
    const p = await h.page(s.handle);
    await p.tick('model:klein-compact');
    await p.click();
    for (let i = 0; i < 5; i++) await h.settled();
    assert.notStrictEqual(p.summary().sentence, 'Changes applied.', 'configuration alone cannot finish Install');
    assert.strictEqual(p.parts('model:klein-compact').line, 'Preparing');
    await p.runTimers();
    assert.strictEqual(p.parts('model:klein-compact').line, 'Preparing');
    assert.strictEqual(p.posts('/setup/model/configure').length, 1);
    assert.strictEqual(p.posts('/setup/model/reconcile').length, 0, 'no recovery or default edit while the provider is unready');
    ready = true;
    await p.runTimers();
    assert.strictEqual(p.summary().sentence, 'Changes applied.');
    assert.strictEqual(p.posts('/setup/model/configure').length, 1);
    assert.strictEqual(p.posts('/setup/model/reconcile').length, 1, 'read the existing pending default once the provider is ready');
  }

  // A sibling observation cannot paint the saved model's row or reopen its install.
  for (const [slot, engine] of [['starter', 'pytorch'], ['choice', 'pytorch'], ['starter', 'lemonade']]) {
    const s = server({overview: {picture_models: [{...h.compact(), prepared: true}, h.full()]}});
    s.record = {plan_id: s.state.plan.id, model_plan_id: 'klein-compact', picture_model_plan_ids: [], rules: [], granted: true};
    const reply = {...preparing(s), engine};
    const sibling = {...reply.status, plan: {id: 'klein-full'}, provider_configuring: false, provider_configured: true,
      ready: false, readiness_state: 'engine_check_needed', readiness_reason: 'The other model needs a check.'};
    if (slot === 'starter') {
      reply.status = sibling;
    } else {
      reply.plan = {id: 'klein-full'};
      reply.choice_status['klein-compact'] = sibling;
    }
    s.handle = (orig => (path, body) => {
      if (path === '/setup/install' && !body) return {...orig(path, body), model_engine: engine};
      if (path.startsWith('/setup/model?')) return reply;
      return orig(path, body);
    })(s.handle);
    const p = await h.page(s.handle);
    assert(p.requests.some(r => r.path === '/setup/model?engine=' + engine && !r.body), engine);
    assert.strictEqual(p.parts('model:klein-compact').line, "Couldn't check", slot);
    assert(!h.allText(p.parts('model:klein-compact').body).includes(sibling.readiness_reason), slot);
    assert(p.summary().button !== 'Install' || p.summary().disabled, slot);
    assert.strictEqual(p.requests.filter(r => r.body).length, 0, 'opening Catalog reads status only');
  }

  // A prepared model with a stale saved check needs an explicit Install.
  // A provider that starts after Configure may be observed again, but it
  // does not get a second Configure under the same click.
  for (const outcome of ['ready', 'needs check after starting', 'approval changed', 'wrong model before Configure', 'wrong model after Configure']) {
    const s = server({overview: {picture_models: [{...h.compact(), prepared: true}, h.full()]}});
    s.record = {plan_id: s.state.plan.id, model_plan_id: 'klein-compact', picture_model_plan_ids: [], rules: [], granted: true};
    let state = 'engine_check_needed', planID = s.state.plan.id, modelPlanID = 'klein-compact';
    const needsCheck = 'The current PyTorch engine and model need their engine check';
    const reply = () => {
      const r = preparing(s);
      r.enabled = true;
      r.setup_plan_id = planID;
      r.status = {...r.status, plan: {id: modelPlanID}, provider_configured: true, provider_configuring: false, ready: state === '',
        readiness_state: state, readiness_reason: state === 'engine_check_needed' ? needsCheck : ''};
      return r;
    };
    s.handle = (orig => (path, body) => {
      if (path === '/setup/model/configure') {
        state = ['ready', 'wrong model after Configure'].includes(outcome) ? '' : 'starting';
        if (outcome === 'wrong model after Configure') modelPlanID = 'klein-full';
        return reply();
      }
      if (path.startsWith('/setup/model?')) return reply();
      return orig(path, body);
    })(s.handle);
    const p = await h.page(s.handle);
    assert.strictEqual(p.summary().button, 'Install');
    assert.strictEqual(p.summary().disabled, false);
    assert.strictEqual(p.parts('model:klein-compact').line, needsCheck);
    assert.strictEqual(p.parts('model:klein-compact').bar.hidden, true);
    assert.strictEqual(p.requests.filter(r => r.body).length, 0, 'opening Catalog reads status only');
    if (outcome === 'approval changed') planID = 'unrelated-plan';
    if (outcome === 'wrong model before Configure') modelPlanID = 'klein-full';
    await p.click();
    for (let i = 0; i < 5; i++) await h.settled();
    const requests = ['approval changed', 'wrong model before Configure'].includes(outcome) ? [] :
      [{plan_id: 'klein-compact', setup_plan_id: s.record.plan_id, engine: 'pytorch'}];
    assert.deepStrictEqual(p.posts('/setup/model/configure').map(r => r.body), requests);
    assert.strictEqual(p.posts('/setup/model/start').length, 0);
    assert.strictEqual(p.posts('/setup/model/advance').length, 0);
    assert.strictEqual(p.posts('/setup/model/reconcile').length, 0);
    if (outcome === 'ready') {
      assert.strictEqual(p.summary().sentence, 'Changes applied.');
    } else if (outcome === 'needs check after starting') {
      assert.strictEqual(p.parts('model:klein-compact').line, 'Preparing');
      state = 'engine_check_needed';
      await p.runTimers();
      assert.strictEqual(p.summary().sentence, "Couldn't check");
      assert.strictEqual(p.parts('model:klein-compact').bar.hidden, true);
      assert(h.allText(p.parts('model:klein-compact').body).includes('Error: ' + needsCheck));
      assert.strictEqual(p.posts('/setup/model/configure').length, 1, 'wait polling cannot authorize another check');
      assert(!p.timers.some(fn => String(fn).includes('setupInstallDrive')));
    } else {
      assert.strictEqual(p.summary().sentence, "Couldn't check");
      assert(h.allText(p.parts('model:klein-compact').body).includes('The current model status does not match the approved picture setup.'));
      assert(!p.timers.some(fn => String(fn).includes('setupInstallDrive')));
    }
  }

  // A settled readiness status is neither a running preparation nor an
  // install failure. It leaves the approved model and engine on their rows.
  for (const [readiness_state, readiness_reason] of [
    ['program_missing', 'Install OpenAbstractions for Diffusers Image from its own installer.'],
    ['turned_off', 'Turned off'],
    ['program_question', 'Waiting for your answer'],
    ['registration_missing', "Can't make pictures: a registration is missing."],
  ]) {
    const s = server();
    let prepared = false;
    const blocked = () => {
      const r = preparing(s);
      r.status = {...r.status, provider_configuring: false, provider_configured: false, ready: false,
        readiness_state, readiness_reason};
      return r;
    };
    s.handle = (orig => (path, body) => {
      if (path === '/setup/model/configure') { prepared = true; return blocked(); }
      if (path === '/setup/model/start' || path.startsWith('/setup/model?')) return prepared ? blocked() : preparing(s);
      return orig(path, body);
    })(s.handle);
    const p = await h.page(s.handle);
    await p.tick('model:klein-compact');
    await p.click();
    for (let i = 0; i < 5; i++) await h.settled();
    assert.strictEqual(p.summary().sentence, readiness_reason, readiness_state);
    assert.strictEqual(p.summary().button, '');
    for (const id of ['pytorch', 'model:klein-compact']) {
      const line = readiness_state !== 'turned_off' ? readiness_reason : id.startsWith('model:')
        ? 'Turned off · Turn on its engine to use this model.'
        : "Turned off · Catalog couldn't confirm a registration to turn on.";
      assert.strictEqual(p.parts(id).line, line);
      assert.strictEqual(p.parts(id).bar.hidden, true);
      assert(!h.allText(p.row(id)).includes('Set up'));
    }
    assert.strictEqual(p.posts('/setup/model/configure').length, 1);
    assert.strictEqual(p.posts('/setup/model/reconcile').length, 0);
    assert.strictEqual(p.posts('/setup/install/failed').length, 0);
    assert(!p.timers.some(fn => String(fn).includes('setupInstallDrive')));
  }

  // A readiness failure shows its check-specific line with the technical
  // reason on the model row, and ends the poll.
  for (const [readiness_state, readiness_reason] of [
    ['could_not_check', 'picture store inventory could not be read'],
    ['engine_check_unavailable', 'The PyTorch model check needs loose files. It cannot check this model from its packs.'],
  ]) {
    const s = server();
    const failedCheck = () => {
      const r = preparing(s);
      r.status = {...r.status, provider_configuring: false, readiness_state, readiness_reason};
      return r;
    };
    s.handle = (orig => (path, body) => {
      if (path === '/setup/model/configure') return failedCheck();
      if (path.startsWith('/setup/model?') && readiness_state === 'could_not_check') return failedCheck();
      if (path === '/setup/model/start' || path.startsWith('/setup/model?')) return preparing(s);
      return orig(path, body);
    })(s.handle);
    const p = await h.page(s.handle);
    await p.tick('model:klein-compact');
    await p.click();
    for (let i = 0; i < 5; i++) await h.settled();
    assert.strictEqual(p.summary().button, 'Try again');
    assert.strictEqual(p.summary().sentence, "Couldn't check");
    assert.strictEqual(p.parts('model:klein-compact').line, "Couldn't check");
    assert.strictEqual(p.parts('pytorch').line, "Couldn't check");
    assert.strictEqual(p.parts('model:klein-compact').bar.hidden, true);
    assert(h.allText(p.parts('model:klein-compact').body).includes('Error: ' + readiness_reason));
    assert.strictEqual(p.posts('/setup/install/failed').length, 1);
    assert.strictEqual(p.posts('/setup/model/configure').length, readiness_state === 'could_not_check' ? 0 : 1);
    assert(!p.timers.some(fn => String(fn).includes('setupInstallDrive')));
  }

  // A preparation the service still reports as running after the configure
  // request ends in the stall sentence with Try again.
  {
    let now = Date.parse('2026-11-09T12:00:00Z');
    class FakeDate extends Date { static now() { return now; } }
    const s = server();
    s.handle = (orig => (path, body) => path === '/setup/model/start' || path === '/setup/model/configure' || path.startsWith('/setup/model?') ? preparing(s) : orig(path, body))(s.handle);
    const p = await h.page(s.handle, {Date: FakeDate});
    await p.tick('model:klein-compact');
    await p.click();
    for (let i = 0; i < 5; i++) await h.settled();
    assert.strictEqual(p.parts('model:klein-compact').line, 'Preparing', 'the row shows the preparation');
    const pass = async () => { const drive = p.timers.filter(fn => String(fn).includes('setupInstallDrive')).at(-1); assert(drive, 'the install keeps polling'); p.timers.length = 0; drive(); for (let i = 0; i < 5; i++) await h.settled(); };
    now += 1000; await pass(); now += 300001; await pass();
    assert.strictEqual(p.summary().sentence, 'FLUX.2 Klein 4B compact did not install.');
    assert.strictEqual(p.summary().button, 'Try again');
    assert.strictEqual(p.parts('model:klein-compact').line, 'Preparing it stopped making progress.');
  }

  // Install on a stopped install counts only what the saved install approved: a model ticked by
  // the page (Qwen3.6 35B for an OpenCode without one) is not part of it.
  {
    const s = server({overview: {coding_model: {...h.overview().coding_model, installed: false}, desktop_integration: {app: 'opencode', coding: true, installed: true}}});
    s.record = {plan_id: 'plan-owner', model_plan_id: 'klein-compact', picture_model_plan_ids: [], rules: [{action: 'a', resource: 'r'}]};
    s.handle = (orig => (path, body) => path === '/setup/model/advance' ? {engine: 'pytorch', plan: {id: 'klein-compact'}, choice_status: {}, status: {approved: true, assets: [{id: 'main', phase: 'requested', transfer: {state: 'running', done: 1e9, total: 8.27 * GB}}]}} : orig(path, body))(s.handle);
    const p = await h.page(s.handle);
    for (let i = 0; i < 5; i++) await h.settled();
    assert.strictEqual(p.summary().sentence, 'Finish installing FLUX.2 Klein 4B compact.', 'the stopped install names only its own row');
    assert.strictEqual(p.parts('coding').box.checked, false, 'a stopped install arrives with its own ticks only');
    await p.click();
    for (let i = 0; i < 5; i++) await h.settled();
    assert.match(p.summary().sentence, /^Installing 1 of 1\./, p.summary().sentence);
    assert.notStrictEqual(p.parts('coding').line, 'Waiting', 'the pre-ticked coding model is no part of the resumed work');
  }

  // A coding-model failure before the engines install says they were not
  // installed either.
  {
    const s = server();
    s.state = h.freshState();
    s.handle = (orig => (path, body) => {
      if (path === '/setup/overview') return h.overview({desktop_integration: {app: 'opencode', coding: true, installed: true}});
      if (path === '/setup/plan') return h.planFor(body, []);
      if (path === '/setup/modelhost/coding') return body ? new Error('reserve: denied') : {status: {plan: h.overview().coding_model, approved: false, assets: []}};
      if (path === '/setup/install' && body) { s.record = {plan_id: body.plan_id, coding_model_plan_id: body.coding_model_plan_id, rules: []}; return {...s.state, approved: true, plan: {id: body.plan_id, selected: body.selected}, install: s.record}; }
      return orig(path, body);
    })(s.handle);
    const p = await h.page(s.handle);
    await p.tick('thenoise');
    await p.click();
    for (let i = 0; i < 5; i++) await h.settled();
    assert.match(p.summary().sentence, /^Qwen3\.6 35B did not install; TheNoise was not installed either\.$/, p.summary().sentence);
    assert.strictEqual(p.parts('coding').line, 'The download stopped.');
  }

  // A refused package (409 on advance-next) names its row and gives the
  // service's refusal sentence; the raw text sits under the row's Technical
  // details.
  {
    const s = server();
    s.state = h.freshState();
    const refusal = "the picture-model provider keeps its state in this account's own folders; Setup leaves it alone while the Panel serves a runtime with its own state folder";
    s.handle = (orig => (path, body) => {
      if (path === '/setup/plan') return h.planFor(body, []);
      if (path === '/setup/install' && body) {
        s.record = {plan_id: body.plan_id, rules: []};
        s.state = {...s.state, approved: true, plan: {id: body.plan_id, selected: body.selected, preparable: true, components: h.catalog.components.filter(c => ['pytorch-engine'].includes(c.id))}, components: [{id: 'pytorch-engine', effect: {phase: 'pending'}}]};
        return {...s.state, install: s.record, model_engine: 'pytorch'};
      }
      if (path === '/setup/advance-next') return new Error(refusal);
      return orig(path, body);
    })(s.handle);
    const p = await h.page(s.handle);
    await p.tick('pytorch');
    await p.click();
    for (let i = 0; i < 5; i++) await h.settled();
    assert.strictEqual(p.summary().sentence, "Diffusers did not install. The picture-model provider keeps its state in this account's own folders.");
    assert.strictEqual(p.parts('pytorch').lineState, 'error');
    assert(h.allText(p.parts('pytorch').body).includes('Technical details   Folder: C:\\pt Error: step apps: ' + refusal), h.allText(p.parts('pytorch').body));
  }

  // An empty Apps group is hidden. Catalog displays download and publisher
  // details only when their values are known.
  {
    const coding={id:'coding-unknown',title:'Coding model',download_bytes:0};
    const s=server({overview:{desktop_integration:null,coding_model:coding}});
    const p=await h.page(s.handle);
    assert.strictEqual(p.get('setup-choices').hidden,true);
    assert.deepStrictEqual(p.rowIDs('setup-app-rows'),[]);
    assert.strictEqual(p.parts('coding').line,'');
    assert(!h.facts(p.parts('coding').body).some(f=>/^(Download|Publisher):/.test(f)));
    s.over.coding_model={...coding,download_bytes:2*GB,repository:'test-publisher/model'};
    await p.context.setupReload();
    assert.strictEqual(p.parts('coding').line,'2 GB download');
    assert(h.facts(p.parts('coding').body).includes('Publisher: test publisher'));
    assert(h.facts(p.parts('coding').body).includes('Download: 2 GB'));
  }

  // A clearable, turned-off package can be selected for removal. Turn on
  // always uses the observed registration and disappears if it is unavailable.
  {
    const target = {name:'thenoise-image', revision:'providers-v2:review-off'};
    const engine = {...h.engines().find(e => e.id === 'thenoise'), adapter:{installed:true},
      readiness_state:'turned_off', readiness_reason:'Turned off', turn_on:target};
    const s = server({overview:{engines:[...h.engines().filter(e => e.id !== 'thenoise'), engine]}});
    let turnOn, refuse = true;
    s.handle = (orig => (path, body) => {
      if (path === '/registry/providers') {
        turnOn = body;
        if (refuse) return {Outcome:'unavailable', Reason:'registration_review'};
        delete engine.turn_on;
        return {Outcome:'applied'};
      }
      return orig(path, body);
    })(s.handle);
    const p = await h.page(s.handle);
    const summary = p.row('thenoise').children[0];
    const button = summary.children.find(n => n.id === 'setup-turn-on-thenoise');
    assert.strictEqual(button.textContent, 'Turn on');
    assert.strictEqual(button.hidden, false);
    assert.strictEqual(summary.children[0].disabled, false, 'the installed package checkbox can be cleared');
    await p.tick('thenoise', false);
    assert.strictEqual(p.parts('thenoise').line, 'Turned off · Will be removed');
    assert.strictEqual(button.disabled, true);
    assert.strictEqual(p.summary().sentence, 'Removes TheNoise.');
    await p.tick('thenoise', true);
    await press(button);
    assert.strictEqual(p.parts('thenoise').line, 'Turned off · This engine needs a registration and your approval before it can be turned on.');
    assert(h.allText(p.parts('thenoise').body).includes('Error: registration_review'));
    refuse = false;
    await press(button);
    assert.deepStrictEqual(turnOn, {edit:'turn_on', name:target.name, revision:target.revision});
    assert.strictEqual(button.hidden, true);
    assert.strictEqual(p.parts('thenoise').line, "Turned off · Catalog couldn't confirm a registration to turn on.");

    delete engine.can_remove;
    await p.context.setupReload();
    assert.strictEqual(summary.children[0].disabled, true, 'remove requires the owning Setup capability');
    assert(h.facts(p.parts('thenoise').body).includes('Remove: Catalog cannot remove this installation.'));
  }

  // The coding row keeps the model's name when known and the recommendation caption.
  for (const [coding_model, title] of [[{}, 'Coding model'], [{title:'Qwen3.6 35B'}, 'Qwen3.6 35B']]) {
    const p = await h.page(server({overview:{coding_model}}).handle);
    assert.strictEqual(p.parts('coding').title, title);
    assert.strictEqual(p.parts('coding').caption, 'Recommended for this computer');
  }

  // The pinned ZIP recovery stays on the package row. A verifiable package
  // is ready to set up. A staged package has its own verified state.
  {
    const s = server();
    let staged = false;
    s.handle = (orig => (path, body) => path === '/setup/modelhost/chat' ? {available: true, plan_id: 'plan-1', feature: {installed: true}, engine: {staged, approval: 'Stage it', approval_digest: 'd', bundled: {available: true, approval_digest: 'b'}}, pin: {archive: 'llama.zip', release: 'b8000', size: 1000, sha256: 'e'.repeat(64)}}
      : path === '/setup/modelhost/engine/bundled' ? (staged = true, {staged: true}) : orig(path, body))(s.handle);
    const p = await h.page(s.handle, {location: {search: '?k=panel-key', hash: '#setup-modelhost'}});
    assert.strictEqual(p.parts('modelhost').line, 'Needs setting up before first use.');
    assert.strictEqual(p.parts('modelhost').details.open, true, 'the link opens the model host row under the Engines heading');
    const body = JSON.stringify(h.facts(p.parts('modelhost').body));
    assert(body.includes('Choose the engine ZIP…'), body);
    const prepare = p.row('modelhost').children[0].children[2];
    assert.strictEqual(prepare.textContent, 'Set up');
    assert.strictEqual(prepare.hidden, false, 'the current plan can prepare the bundled package');
    await prepare.onclick({preventDefault() {}});
    await h.settled();
    assert.deepStrictEqual(p.posts('/setup/modelhost/engine/bundled').map(r => r.body), [{plan_id: 'plan-1', approval_digest: 'b', confirm: true}]);
    assert.strictEqual(p.parts('modelhost').line, 'Ready');
    assert.strictEqual(prepare.hidden, true);
  }

  {
    const s = server();
    s.handle = (orig => (path, body) => path === '/setup/modelhost/chat' ? {available: true, feature: {installed: true}, engine: {staged: false, bundled: {available: true, approval_digest: 'b'}}} : orig(path, body))(s.handle);
    const warnings=[];
    const p = await h.page(s.handle,{console:{...console,warn:message=>warnings.push(message)}});
    const prepare = p.row('modelhost').children[0].children[2];
    assert.strictEqual(p.parts('modelhost').line, '');
    assert(warnings.includes('Catalog could not determine the local engine package status'));
    assert.strictEqual(prepare.hidden, true, 'the bundled action needs a current plan');
    await prepare.onclick({preventDefault() {}});
    assert.deepStrictEqual(p.posts('/setup/modelhost/engine/bundled'), []);
  }

  // A failed reread both logs the gap and clears a previous Set up action.
  {
    const s = server();
    let fail=false;
    s.handle = (orig => (path, body) => path === '/setup/modelhost/chat'
      ? fail ? new Error('service resolution: runtime_unavailable') : {available:true,plan_id:'p',feature:{installed:true},engine:{bundled:{available:true,approval_digest:'b'}}}
      : orig(path, body))(s.handle);
    const warnings=[];
    const p = await h.page(s.handle,{console:{...console,warn:message=>warnings.push(message)}});
    assert.strictEqual(p.parts('modelhost').line, 'Needs setting up before first use.');
    const prepare=p.row('modelhost').children[0].children[2];
    fail=true;await p.context.setupReadHost();
    assert.strictEqual(p.parts('modelhost').line, '');
    assert.strictEqual(p.parts('modelhost').lineState, 'idle');
    assert(prepare.hidden);
    assert(warnings.includes('Catalog could not determine the local engine package status'));
    await prepare.onclick({preventDefault() {}});
    assert.deepStrictEqual(p.posts('/setup/modelhost/engine/bundled'),[]);
  }
  done = true;
  console.log('setup page: ok');
})().catch(error => { console.error(error); process.exit(1); });

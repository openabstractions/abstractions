// The Setup page's test harness: it runs the served page script (the
// shell's plain script, serviceCommonScript and setupPageBody's script)
// against a fake DOM and in-memory replies, without a browser or service.
const fs = require('fs'), vm = require('../panel_record_test_helper.js').vm, assert = require('assert');

function source() {
  const go = fs.readFileSync(__dirname + '/../setup_page.go', 'utf8');
  const marker = 'var setupPageBody = `', start = go.indexOf(marker) + marker.length;
  assert(start >= marker.length, 'setupPageBody not found');
  let script = go.slice(start, go.indexOf('</script>`', start)).split('<script>')[1];
  // The opening glue joins the shared page constants, serviceCommonScript
  // first; each one is read from the monitor Go file that declares it.
  const glueMatch = /^` \+ serviceCommonScript((?: \+ \w+)*) \+ `/.exec(script);
  assert(glueMatch, 'serviceCommonScript glue not found');
  const glue = glueMatch[0];
  const glueNames = ['serviceCommonScript', ...glueMatch[1].split(' + ').filter(Boolean)];
  const publishers = '` + setupPublishersJSON + `';
  assert(script.includes(publishers), 'setupPublishersJSON glue not found');
  script = script.replace(publishers, fs.readFileSync(__dirname + '/../setup_publishers.json', 'utf8'));
  // The Setup engines' upstream facts and staged components, as
  // setupUpstreamJSON and setupStagedComponentsJSON derive them.
  const engines = Object.values(JSON.parse(fs.readFileSync(__dirname + '/../../mcp-gateway/product/setup_engines.json', 'utf8')));
  const upstream = {}, staged = [];
  for (const e of engines) {
    if (e.upstream && e.install && e.install.feature) upstream[e.install.feature] = e.upstream;
    if (e.install && e.install.staged_install === 'provider-runtime' && e.component) staged.push(e.component);
  }
  for (const [glue, value] of [['` + setupUpstreamJSON() + `', upstream], ['` + setupStagedComponentsJSON() + `', staged.sort()]]) {
    assert(script.includes(glue), glue + ' glue not found');
    script = script.replace(glue, JSON.stringify(value));
  }
  const goFiles = fs.readdirSync(__dirname + '/..').filter(f => f.endsWith('.go') && !f.endsWith('_test.go')).map(f => fs.readFileSync(__dirname + '/../' + f, 'utf8'));
  const goConst = name => {
    const marker = 'const ' + name + ' = `', src = goFiles.find(g => g.includes(marker));
    assert(src, name + ' not found in the monitor Go files');
    const start = src.indexOf(marker) + marker.length;
    return src.slice(start, src.indexOf('`', start));
  };
  script = script.replace(glue, () => glueNames.map(goConst).join(''));
  const shell = fs.readFileSync(__dirname + '/../panel_shell.go', 'utf8'), plainMarker = 'const plainScript = `';
  const plainStart = shell.indexOf(plainMarker) + plainMarker.length;
  const plain = shell.slice(plainStart, shell.indexOf('`', plainStart)).split('<script>')[1].split('</script>')[0];
  return plain + '\n' + script;
}

// node is a fake element: attributes are kept as attributes and properties,
// so the page and the Panel rules read them either way.
function node(tag) {
  const n = {tagName: tag ? String(tag).toUpperCase() : undefined, textContent: '', className: '', hidden: false, disabled: false, checked: false,
    dataset: {}, children: [], attrs: {},
    append(...items) { this.children.push(...items); }, replaceChildren(...items) { this.children = [...items]; },
    setAttribute(name, value) { this.attrs[name] = String(value); this[name] = String(value); },
    getAttribute(name) { return Object.prototype.hasOwnProperty.call(this.attrs, name) ? this.attrs[name] : null; },
    hasAttribute(name) { return Object.prototype.hasOwnProperty.call(this.attrs, name); },
    removeAttribute(name) { delete this.attrs[name]; delete this[name]; }};
  return n;
}
const settled = async () => { for (let i = 0; i < 80; i++) await new Promise(resolve => setImmediate(resolve)); };
// A GB is 1024³ bytes, as oaBytes and Windows Explorer count it.
const GB = 1024 ** 3;
const lists = ['setup-app-rows', 'setup-chat-rows', 'setup-picture-rows', 'setup-engine-rows', 'setup-oa-rows'];

// Fixtures: this release's catalogue on a Strix Halo computer. The picture
// engines are pinned; Lemonade, OpenCode's own package and the OA build of
// ComfyUI are not (OpenAbstractions builds no ComfyUI, owner 2026-11-11).
const catalog = {choices: [{id: 'comfyui', application: true, title: 'ComfyUI', components: ['comfyui-app']}, {id: 'opencode', application: true, title: 'OpenCode', components: ['opencode-official']},
  {id: 'lemonade', title: 'Lemonade (OpenAbstractions build)', components: ['lemonade-engine']}, {id: 'example', title: 'Example', components: ['example-engine']}, {id: 'pytorch', title: 'PyTorch', components: ['pytorch-engine']}],
  components: [{id: 'comfyui-app', title: 'ComfyUI with OpenAbstractions image tools', pending: 'OpenAbstractions no longer builds ComfyUI'},
    {id: 'lemonade-engine', pending: 'Not available in this release yet'}, {id: 'opencode-official', pending: 'Install OpenCode through OpenAbstractions Setup'},
    {id: 'example-engine', title: 'Example', artifact: {version: '0.9.1', sha256: 'a'.repeat(64), bytes: 1.1 * GB, publisher: 'lemonade-sdk', license: 'Apache-2.0 and bundled dependency licenses'}},
    {id: 'pytorch-engine', title: 'PyTorch', artifact: {version: '2.11.0', sha256: 'b'.repeat(64), bytes: 1.2 * GB, publisher: 'openabstractions', license: 'PSF-2.0'}}]};
const model = (id, title, bytes, extra = {}) => ({id, title, name: title, model: id, repository: 'black-forest-labs/' + id, revision: 'f'.repeat(40), source: 'https://huggingface.co/black-forest-labs/' + id,
  licenses: ['Apache-2.0'], download_bytes: bytes, peak_bytes: bytes + 2 * GB, assets: [{id: 'main', license_url: 'https://www.apache.org/licenses/LICENSE-2.0', download: {bytes, label: 'Main weights'}}], recommended: false, prepared: false, selected: false, caption: 'Full precision, larger', ...extra});
const compact = () => model('klein-compact', 'FLUX.2 Klein 4B compact', 8.27 * GB, {recommended: true, selected: true, caption: 'Recommended for this PC'});
const full = () => model('klein-full', 'FLUX.2 Klein 4B full precision', 16.1 * GB);
const overview = (over = {}) => ({version: '0.8.0', offered: ['example', 'pytorch'], picture_engine: 'pytorch',
  installed: {}, picture_models: [compact(), full()], picture_needed_by: [],
  coding_model: {...model('qwen', 'Qwen3.6 35B', 22.9 * GB), repository: 'unsloth/Qwen3.6-35B', source: 'https://huggingface.co/unsloth/Qwen3.6-35B', installed: false, used_by: []},
  engines: engines(), ...over});
// engines are the overview's Engines rows on a Strix Halo computer, as
// setupEngines writes them; withLemonade adds the core's Lemonade provider.
const engines = (lemonade = null) => [{id: 'modelhost', title: 'llama.cpp', caption: 'Chat and embeddings', kind: 'included'}, ...(lemonade ? [{id: 'lemonade', title: 'Lemonade', caption: 'Pictures, speech and transcription', kind: 'provider', ready: !!lemonade.ready}] : []),
  {id: 'pytorch', title: 'Diffusers', caption: 'Pictures and video on AMD graphics', kind: 'package', can_remove: true}, {id: 'example', title: 'Example', caption: 'Pictures on the processor', kind: 'package', can_remove: true}];
const installedRow = id => ({id, effect: {phase: 'installed'}});
// ownerState: the owner's computer: the picture engine and Example
// installed under this release's plan, OpenCode with Qwen3.6 35B, no
// picture model.
const ownerState = (over = {}) => ({approved: true, current_catalog: true, catalog, plan: {id: 'plan-owner', selected: ['pytorch', 'example'], components: catalog.components.filter(c => ['pytorch-engine', 'example-engine'].includes(c.id))},
  components: [installedRow('pytorch-engine'), installedRow('example-engine')], ...over});
const ownerOverview = (over = {}) => overview({installed: {'pytorch-engine': {bytes: 1.67 * GB, folder: 'C:\\pt'}, 'example-engine': {bytes: 4.82 * GB, folder: 'C:\\tn'}},
  coding_model: {...overview().coding_model, installed: true, used_by: ['OpenCode']}, coding_needed_by: ['OpenCode'], ...over});
const freshState = () => ({approved: false, current_catalog: true, catalog, plan: {}, components: []});
// plan is the server's review of a request: added packages are those not
// installed at their pins, the picture models those it names.
function planFor(body, installed = [], over = {}) {
  const offers = [compact(), full()].map(m => ({...m, selected: (body.picture_model_plan_ids || []).includes(m.id)}));
  const added = [];
  for (const id of body.selected || []) for (const c of (catalog.choices.find(x => x.id === id) || {}).components || []) {
    if (installed.includes(c)) continue; const a = (catalog.components.find(x => x.id === c) || {}).artifact || {};
    added.push({component_id: c, download_bytes: Number(a.bytes || 0) + Number((((a.native_resources || {}).backend || {}).archive || {}).bytes || 0), disk_bytes: 2 * Number(a.bytes || 0)});
  }
  const coding = body.coding_model_plan_id ? overview().coding_model : null;
  return {id: (body.selected || []).length ? 'plan-' + body.selected.join('-') : 'coding-model-qwen', selected: body.selected || [], preparable: true, blockers: [], added,
    add_download_bytes: added.reduce((n, a) => n + a.download_bytes, 0), add_disk_bytes: added.reduce((n, a) => n + a.disk_bytes, 0),
    picture_models: (body.selected || []).length ? offers : [], picture_model: offers.find(m => m.selected && m.recommended) || null, coding_model: coding,
    disk: {volume: 'C:', free_bytes: 400 * GB}, ...over};
}

// stateEngines are the release's Setup engine facts, as /setup/state sends
// them (TestSetupPageEnginesMatchTheScriptsFormerLists).
const stateEngines = {features: ['lemonade', 'pytorch'], pictures: ['lemonade', 'pytorch'], starter: 'lemonade'};

// page starts the page with handle(path, body) answering each request and
// returns the fake DOM, every request and every notice.
async function page(handle, extra = {}) {
  const fields = new Map(), get = id => { if (!fields.has(id)) fields.set(id, node()); return fields.get(id); };
  const requests = [], notices = [], timers = [];
  const context = {
    document: {documentElement: {dataset: {}}, getElementById: get, createElement: tag => node(tag), querySelectorAll: () => []},
    location: {search: '?k=panel-key', hash: ''}, URLSearchParams, console, Promise,
    setTimeout: fn => { timers.push(fn); return timers.length; }, clearTimeout: () => {},
    fetch: async (path, options) => {
      const body = options && options.body ? JSON.parse(options.body) : null; requests.push({path, body});
      if (path === '/setup/notice') { notices.push(body); return {ok: true, json: async () => ({logged: true})}; }
      const reply = await handle(path, body);
      if (reply === undefined) return {ok: false, text: async () => 'unexpected request ' + path};
      if (reply instanceof Error) return {ok: false, text: async () => reply.message};
      // Every Setup state reply of the service carries its engine facts
      // (setupPanelStatus.Engines); a fixture reply gets the release's.
      const sent = reply && typeof reply === 'object' && !Array.isArray(reply) && ('plan' in reply || 'components' in reply) && !('engines' in reply) ? {...reply, engines: stateEngines} : reply;
      return {ok: true, json: async () => JSON.parse(JSON.stringify(sent))};
    },
    ...extra,
  };
  vm.runInNewContext(source(), context);
  await settled();
  const row = id => { const key = 'setup-row-' + id.replace(/[^a-z0-9-]/gi, '-'); for (const list of lists) { const hit = get(list).children.find(c => c.id === key); if (hit) return hit; } return undefined; };
  const parts = id => { const r = row(id); assert(r, 'no row ' + id); const summary = r.children[0], box = summary.children[0].tagName === 'INPUT' ? summary.children[0] : null, text = summary.children[1];
    return {details: r, box, title: text.children[0].textContent, caption: text.children[1].textContent, line: text.children[2].textContent, lineState: text.children[2].attrs['data-state'], bar: text.children[3], body: r.children[1]}; };
  const tick = async (id, on = true) => { const b = parts(id).box; b.checked = on; b.onchange(); await settled(); };
  const click = async () => { await get('setup-install').onclick(); await settled(); };
  const summary = () => ({sentence: get('setup-status').textContent, facts: get('setup-facts').textContent, button: get('setup-install').hidden ? '' : get('setup-install').textContent, disabled: get('setup-install').disabled});
  const rowIDs = list => get(list).children.map(c => c.id);
  // runTimers fires the page's pending timers n times, settling after each.
  // It fails when no timer was pending: the test never drove the page.
  const runTimers = async (n = 1) => { let fired = 0; for (let i = 0; i < n; i++) { const pending = timers.splice(0); fired += pending.length; for (const fn of pending) fn(); for (let j = 0; j < 5; j++) await settled(); } assert(fired > 0, 'runTimers: no timer was pending'); };
  return {get, row, parts, tick, click, summary, rowIDs, requests, notices, timers, runTimers, context, posts: path => requests.filter(r => r.path === path && r.body)};
}
// allText is every text under node, for a page-wide wording check.
function allText(n) { return [n.textContent || '', ...(n.children || []).map(allText)].join(' '); }
// facts lists a row's detail facts as "label: value" lines.
function facts(body) { return body.children.filter(c => c.tagName === 'DIV' && c.className === 'oa-row').map(c => c.children[0].children[0].textContent + ': ' + c.children[1].children.map(x => x.textContent).join(' ')); }

module.exports = {allText, engines, page, settled, node, GB, catalog, overview, ownerOverview, ownerState, freshState, planFor, compact, full, facts, installedRow, lists};

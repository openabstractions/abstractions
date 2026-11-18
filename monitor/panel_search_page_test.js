// Run by TestPanelSearchFindsAppRows with a JSON file: the served Apps page
// and the served /setup/integrations and /apps/rows replies. The sidebar search on that page
// finds OpenCode as an app row and a page by its name, and a hit
// opens Apps scrolled to the row the Apps page drew.
require('../openabstractions-flat/abstraction-identity/javascript/test/runtime-isolation.mjs');
if (process.argv.length < 3) {
  require('node:test').test('Panel search finds app rows', {skip: 'run by TestPanelSearchFindsAppRows (monitor), which serves the page this test reads'});
  return;
}
const fs = require('fs'), assert = require('assert'), vm = require('./panel_record_test_helper.js').vm;
const fixture = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
const html = fixture.page;
const unescape = s => s.replace(/&#34;/g, '"').replace(/&#39;/g, "'").replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&amp;/g, '&');
const source = (file, name) => { const s = fs.readFileSync(__dirname + '/' + file, 'utf8'), m = 'const ' + name + ' = `', i = s.indexOf(m) + m.length; assert(i >= m.length, name); return s.slice(i, s.indexOf('`', i)); };

const node = (tag = 'div') => ({tagName: String(tag).toUpperCase(), textContent: '', className: '', hidden: false, disabled: false, attrs: {}, children: [], dataset: {}, href: '', classList: {add() {}, remove() {}},
  replaceChildren(...v) { this.children = [...v]; }, append(...v) { this.children.push(...v); }, setAttribute(k, v) { this.attrs[k] = String(v); }, getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; },
  removeAttribute(k) { delete this.attrs[k]; }, addEventListener() {}, removeEventListener() {}});

// The search script exactly as the served page carries it.
const script = html.split('<script>').map(s => s.split('</script>')[0]).find(s => s.includes("getElementById('oa-nav-search')"));
assert(script, 'the served Apps page carries the search script');
assert(html.includes('id="oa-nav-search"'), 'the served Apps page carries the search box');

function fetchFor() {
  return async (path, opts) => {
    if (path.startsWith('/panel/badge.json')) return new Promise(() => {});
    if (path === '/runtime') return {ok: true, json: async () => ({capabilities: []})};
    if (path === '/setup/integrations') return {ok: true, json: async () => fixture.integrations};
    if (path === '/apps/rows') return {ok: true, json: async () => fixture.rows};
    if (path === '/apps/removed') return {ok: true, json: async () => ({entries: []})};
    if (path.startsWith('/apps/registrations?')) {
      const q = new URLSearchParams(path.split('?')[1]); if (q.get('wait_ms') !== '0') return new Promise(() => {});
      return {ok: true, json: async () => ({outcome: 'page', cursor: 'c', entries: []})};
    }
    // Models and Services are unavailable here: their failed reads add nothing.
    return {ok: false, json: async () => ({})};
  };
}

(async () => {
  // 1. The sidebar as served: its page items and section hits.
  const items = [], hits = [];
  for (const m of html.matchAll(/<a class="(oa-nav-item[^"]*|oa-nav-hit)" href="([^"]*)"[^>]*data-search="([^"]*)"/g)) {
    const a = node('a'); a.href = unescape(m[2]); a.attrs['data-search'] = unescape(m[3]);
    if (m[1] === 'oa-nav-hit') { a.hidden = true; hits.push(a); } else items.push(a);
  }
  assert(items.length > 5 && hits.length > 5, 'the served sidebar lists pages and sections');
  const hitBox = node(); hitBox.hidden = true; hitBox.children = hits;
  const none = node(); none.hidden = true;
  const listeners = {};
  const input = {value: '', addEventListener: (name, fn) => { (listeners[name] = listeners[name] || []).push(fn); }};
  const fetched = [];
  const context = {console, URLSearchParams, location: {search: '?k=setup-test-key', pathname: '/work', href: ''},
    fetch: (path, opts) => { fetched.push([path, opts]); return fetchFor()(path, opts); },
    document: {getElementById: id => id === 'oa-nav-search' ? input : null, createElement: node, createTextNode: text => ({textContent: text}), addEventListener() {}, visibilityState: 'visible',
      querySelectorAll: sel => {
        if (sel === '.oa-nav .oa-nav-item') return items;
        if (sel === '.oa-nav .oa-nav-hit') return hitBox.children;
        if (sel === '.oa-nav .oa-nav-hits') return [hitBox];
        if (sel === '.oa-nav .oa-nav-nohits') return [none];
        if (sel === '.oa-nav .oa-nav-item, .oa-nav .oa-nav-hit') return items.concat(hitBox.children);
        return [];
      }}};
  vm.createContext(context);
  vm.runInContext(script, context);
  const settle = () => new Promise(r => setTimeout(r, 20));
  const type = async text => { input.value = text; for (const fn of listeners.input) fn(); await settle(); };
  const shown = () => items.concat(hitBox.children).filter(a => !a.hidden).map(a => a.href);

  for (const [query, title] of [['OpenCode', 'OpenCode'], ['opencode', 'OpenCode']]) {
    await type(query);
    const want = '/?k=setup-test-key&find=' + encodeURIComponent(title);
    assert(shown().includes(want), query + ' finds the ' + title + ' row on Apps: ' + shown().join(', '));
    assert(none.hidden, query + ' does not say nothing matches');
    let prevented = false;
    for (const fn of listeners.keydown) fn({key: 'Enter', preventDefault: () => { prevented = true; }});
    assert(prevented && context.location.href === shown()[0], 'Enter opens the first hit');
  }
  for (const [path, opts] of fetched.filter(([p]) => !p.startsWith('/panel/badge.json'))) {
    assert.strictEqual(opts && opts.headers && opts.headers['X-Panel-Key'], 'setup-test-key', path + ' sends the Panel key');
  }
  await type('Models');
  assert(shown().some(h => h.startsWith('/inference?k=')), 'a page name still finds its page: ' + shown().join(', '));
  await type('zzzz');
  assert(!none.hidden, 'no match says so');

  // 2. The hit opens Apps: the Apps page draws its rows from the same reply,
  //    and the search script scrolls to the row named in ?find=.
  for (const title of ['OpenCode']) {
    const fields = new Map(), el = id => { if (!fields.has(id)) fields.set(id, node()); return fields.get(id); };
    const rows = () => el('apps-yours').children.map(r => Object.assign(r, {label: r.children[0].children[0]}));
    let scrolled = null;
    const page = {console, URLSearchParams, AbortController, location: {search: '?k=setup-test-key&find=' + encodeURIComponent(title)}, setTimeout, clearTimeout,
      fetch: fetchFor(),
      document: {getElementById: id => id === 'oa-nav-search' ? {addEventListener() {}} : el(id), createElement: node, createTextNode: text => ({textContent: text}),
        documentElement: {dataset: {}}, visibilityState: 'visible', addEventListener() {},
        querySelectorAll: sel => {
          if (sel !== '.oa-content .oa-row-label, .oa-content h2, .oa-content h3') return [];
          return rows().map(r => { r.label.closest = () => r; r.scrollIntoView = () => { scrolled = r; }; return r.label; });
        }}};
    page.window = page; vm.createContext(page);
    vm.runInContext(source('panel_shell.go', 'plainScript').split('<script>')[1].split('</script>')[0], page);
    vm.runInContext(script, page);
    vm.runInContext(source('service_page.go', 'serviceCommonScript') + source('service_page.go', 'appsRowScript') + source('service_page.go', 'appsPageScript'), page);
    await page.appsArrived;
    for (let i = 0; i < 20 && !scrolled; i++) await new Promise(r => setTimeout(r, 260));
    assert(scrolled && scrolled.label.textContent === title, 'Apps opens at the ' + title + ' row');
    assert.strictEqual(scrolled.getAttribute('data-found'), '', 'the found row is marked');
    page.appsRun.abort();
  }
  console.log('panel_search_page_test: ok');
  // The Apps page's own refresh timers would keep node running.
  process.exit(0);
})().catch(e => { console.error(e); process.exit(1); });

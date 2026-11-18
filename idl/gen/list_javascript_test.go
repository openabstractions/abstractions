package main

import (
	"testing"
)

func init() {
	addListLane("javascript", func(t *testing.T, d *Definition) {
		dir := t.TempDir()
		scenarios := listFixture(t, dir)
		writeNamespaceFile(t, dir, "rec.mjs", genJS(d))
		writeNamespaceFile(t, dir, "runner.mjs", listJSRunner)
		judgeListRun(t, scenarios, runListProbe(t, dir, "node", "runner.mjs"))
	})
}

const listJSRunner = `import { readFileSync } from 'node:fs';
import * as rec from './rec.mjs';
const script = JSON.parse(readFileSync('script.json', 'utf8'));
class StandIn {
  constructor(calls, limit, field) { this.calls = calls; this.limit = limit; this.field = field; this.n = 0; this.bad = ''; }
  async exchangeFrame(raw) {
    const q = JSON.parse(new TextDecoder().decode(raw)).arguments;
    if (this.n >= this.calls.length) { this.bad = 'a call past the script'; throw new Error(this.bad); }
    const c = this.calls[this.n++];
    if (q[this.field] !== c.cursor || BigInt(q.limit) !== BigInt(this.limit)) this.bad = ` + "`call ${this.n} sent ${JSON.stringify(q)}`" + `;
    return new TextEncoder().encode(c.reply);
  }
}
const describe = (e) => e instanceof rec.ListRefusal ? 'refused:' + e.outcome : e instanceof rec.ServiceError ? 'error:' + e.code : 'untyped:' + e;
const report = {};
const ids = (records) => records.map(r => r.id).join(',');
for (const sc of script.scenarios) {
  if (sc.method === 'ObserveEntries') {
    const follow = new StandIn(sc.calls, script.limit, sc.field);
    const steps = []; let given = 0, end = 'end';
    const it = new rec.BookClient(follow).observeEntriesPages(sc.start, BigInt(script.limit), 0n);
    for (;;) {
      let step;
      try { step = await it.next(); } catch (e) {
        if (e instanceof rec.ListRestart) { steps.push('restart'); continue; }
        end = describe(e); break;
      }
      if (step.done) break;
      steps.push(step.value.outcome + ':' + ids(step.value.entries));
      if (++given === sc.stop_after) { end = 'stopped'; await it.return(); break; }
    }
    steps.push(end);
    report[sc.name] = { steps, steps_calls: follow.n, bad: follow.bad };
    continue;
  }
  if (sc.method === 'ListShelves') {
    const pages = new StandIn(sc.calls, script.limit, sc.field);
    const steps = []; let end = 'end';
    const it = new rec.BookClient(pages).listShelvesPages(BigInt(script.limit));
    for (;;) {
      let step;
      try { step = await it.next(); } catch (e) {
        if (e instanceof rec.ListRestart) { steps.push('restart'); continue; }
        end = describe(e); break;
      }
      if (step.done) break;
      steps.push('page:' + ids(step.value.books) + '|' + ids(step.value.notes));
    }
    steps.push(end);
    report[sc.name] = { pages: steps, pages_calls: pages.n, bad: pages.bad };
    continue;
  }
  const items = new StandIn(sc.calls, script.limit, sc.field);
  const steps = []; let given = 0, end = 'end';
  const it = new rec.BookClient(items).listEntriesItems(BigInt(script.limit));
  for (;;) {
    let step;
    try { step = await it.next(); } catch (e) {
      if (e instanceof rec.ListRestart) { steps.push('restart'); continue; }
      end = describe(e); break;
    }
    if (step.done) break;
    steps.push('item:' + step.value.id);
    if (++given === sc.stop_after) { end = 'stopped'; await it.return(); break; }
  }
  steps.push(end);
  const all = new StandIn(sc.calls, script.limit, sc.field);
  let summary;
  try { summary = 'all:' + (await new rec.BookClient(all).listEntriesAll(BigInt(script.limit))).map(e => e.id).join(','); } catch (e) { summary = describe(e); }
  report[sc.name] = { items: steps, items_calls: items.n, all: summary, all_calls: all.n, bad: items.bad + all.bad };
}
process.stdout.write(JSON.stringify(report));
`

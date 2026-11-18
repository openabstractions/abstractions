package main

import (
	"fmt"
	"strings"
)

// jsListCommon is the list helpers' shared code in a JavaScript module.
// _ListItems is an async iterator object: a step that rejects with
// ListRestart leaves it usable, and the next step reads the list again from
// its first item. Steps run one after another.
const jsListCommon = `
export class ListRestart extends Error {
  constructor(service, method) { super(` + "`${service} ${method}: the list restarts after a gap`" + `); this.name = "ListRestart"; this.service = service; this.method = method; }
}
export class ListRefusal extends Error {
  constructor(service, method, outcome, page) { super(` + "`${service} ${method}: list refused: ${outcome}`" + `); this.name = "ListRefusal"; this.service = service; this.method = method; this.outcome = outcome; this.page = page; }
}
class _ListItems {
  // A follower (follow true) reads an observation: pages answers whose outcome
  // is in pages from cursor, never ends by itself, keeps a repeated cursor and
  // asks again after a call's error.
  constructor(read, service, method, pages, items, next, end, cursor = "", gap = "gap", follow = false) {
    this._read = read; this._service = service; this._method = method; this._pages = pages; this._itemsName = items; this._next = next; this._end = end;
    this._gap = gap; this._follow = follow;
    this._cursor = cursor; this._held = false; this._items = []; this._at = 0; this._last = false; this._done = false; this._tail = Promise.resolve();
    this._restarted = false; this._stalled = null;
  }
  [Symbol.asyncIterator]() { return this; }
  next() { const step = this._tail.then(() => this._step()); this._tail = step.catch(() => {}); return step; }
  async return() { this._done = true; return { done: true, value: undefined }; }
  async _step() {
    for (;;) {
      if (this._at < this._items.length) { this._held = true; return { done: false, value: this._items[this._at++] }; }
      if (this._done || this._last) { this._done = true; return { done: true, value: undefined }; }
      if (this._stalled !== null) { this._done = true; throw new ListRefusal(this._service, this._method, "stalled", this._stalled); }
      let page;
      try { page = await this._read(this._cursor); } catch (e) { this._done = !this._follow; throw e; }
      if (page.outcome === this._gap) {
        if (this._restarted) { this._done = true; throw new ListRefusal(this._service, this._method, "stalled", page); }
        this._restarted = true; this._cursor = "";
        if (this._held) { this._held = false; throw new ListRestart(this._service, this._method); }
        continue;
      }
      if (!this._pages.includes(page.outcome)) { this._done = true; throw new ListRefusal(this._service, this._method, page.outcome, page); }
      const asked = this._cursor;
      this._items = this._itemsName === null ? [page] : page[this._itemsName]; this._at = 0; this._cursor = page[this._next]; this._restarted = false;
      this._last = !this._follow && (this._cursor === "" || (this._end !== null && page[this._end] === true));
      if (!this._follow && !this._last && this._cursor === asked) this._stalled = page;
    }
  }
}
async function _listAll(items) {
  let out = [];
  for (;;) {
    try { for await (const item of items) out.push(item); return out; }
    catch (e) { if (!(e instanceof ListRestart)) throw e; out = []; }
  }
}
`

const jsListDecls = `export declare class ListRestart extends Error {
  constructor(service: string, method: string);
  service: string;
  method: string;
}
`
const jsListRefusalDecl = `export declare class ListRefusal extends Error {
  constructor(service: string, method: string, outcome: string, page: unknown);
  service: string;
  method: string;
  outcome: string;
  page: unknown;
}
`

func jsListTypes(b *strings.Builder, s *Definition) {
	if hasList(s) {
		b.WriteString(jsListCommon)
	}
}

func jsList(b *strings.Builder, s *Definition, svc Service, m Method) {
	if m.List == "" {
		return
	}
	shape, err := listFields(s, m)
	if err != nil {
		panic(err) // Parsing validated every list method.
	}
	cursor := observeLocal(m, "javascript", "_listCursor")
	var params, call []string
	for _, f := range m.Args {
		if f.Name == m.List {
			call = append(call, cursor)
			continue
		}
		params = append(params, f.Ident("javascript"))
		call = append(call, f.Ident("javascript"))
	}
	end := "null"
	if shape.end != nil {
		end = fmt.Sprintf("%q", shape.end.Ident("javascript"))
	}
	helpers := listHelperNames(m)[3]
	b.WriteString(commentLines("  // ", listPagesDoc(m, helpers[2])))
	fmt.Fprintf(b, "  %s(%s) { return new _ListItems((%s) => this.%s(%s), %q, %q, [%q], null, %q, %s); }\n", helpers[2], strings.Join(params, ", "), cursor, camelCase(m.Name), strings.Join(call, ", "), svc.WireName, m.Name, shape.page, shape.next.Ident("javascript"), end)
	if shape.items.Name == "" {
		return
	}
	b.WriteString(commentLines("  // ", listDoc(m, helpers[0])))
	fmt.Fprintf(b, "  %s(%s) { return new _ListItems((%s) => this.%s(%s), %q, %q, [%q], %q, %q, %s); }\n", helpers[0], strings.Join(params, ", "), cursor, camelCase(m.Name), strings.Join(call, ", "), svc.WireName, m.Name, shape.page, shape.items.Ident("javascript"), shape.next.Ident("javascript"), end)
	b.WriteString(commentLines("  // ", listAllDoc(m, helpers[1])))
	fmt.Fprintf(b, "  async %s(%s) { return _listAll(this.%s(%s)); }\n", helpers[1], strings.Join(params, ", "), helpers[0], strings.Join(params, ", "))
}

// jsListMethodDecls are the declarations of m's list helpers; params are the
// declared arguments of m in order.
func (d *jsTypes) listMethodDecls(m Method, params []string) (string, error) {
	if m.List == "" || d.s.NoIPC {
		return "", nil
	}
	shape, err := listFields(d.s, m)
	if err != nil {
		return "", err
	}
	page, err := d.field(m.Result)
	if err != nil {
		return "", err
	}
	var rest []string
	for i, f := range legacyServiceMethod(m).Args {
		if f.Name != m.List {
			rest = append(rest, params[i])
		}
	}
	helpers := listHelperNames(m)[3]
	pages := fmt.Sprintf("  %s(%s): AsyncIterableIterator<%s>;\n", helpers[2], strings.Join(rest, ", "), page)
	if shape.items.Name == "" {
		return pages, nil
	}
	item, err := d.field(Field{Type: listElement(shape.items.Type), Name: shape.items.Name, Omit: "never"})
	if err != nil {
		return "", err
	}
	return pages + fmt.Sprintf("  %s(%s): AsyncIterableIterator<%s>;\n  %s(%s): Promise<%s[]>;\n", helpers[0], strings.Join(rest, ", "), item, helpers[1], strings.Join(rest, ", "), item), nil
}

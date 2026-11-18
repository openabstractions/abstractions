package main

import (
	"fmt"
	"strings"
)

// pyListCommon is the list helpers' shared code in a Python module. _ListItems
// gives items, or whole pages when items is None. It is an iterator object: a step that raises ListRestart leaves it usable, and
// the next step reads the list again from its first item.
const pyListCommon = `

class ListRestart(Exception):
    """A list helper's report of a gap after it gave items: the next step reads
    the list again from its first item. Drop what this reading gave."""

    def __init__(self, service, method):
        super().__init__(f"{service} {method}: the list restarts after a gap")
        self.service = service
        self.method = method


class ListRefusal(Exception):
    """Ends a list helper when a page answers outcome, which is neither the
    list's page word nor gap, or stalled: a page whose next cursor is the one
    just asked for, or a gap directly after a restart. page is that page
    record."""

    def __init__(self, service, method, outcome, page):
        super().__init__(f"{service} {method}: list refused: {outcome}")
        self.service = service
        self.method = method
        self.outcome = outcome
        self.page = page


class _ListItems:
    # A follower (follow=True) reads an observation: pages answers whose outcome
    # is in pages from cursor, never ends by itself, keeps a repeated cursor and
    # asks again after a call's error.
    def __init__(self, read, service, method, pages, items, next, end, cursor="", gap="gap", follow=False):
        self._read, self._service, self._method = read, service, method
        self._pages, self._items_name, self._next, self._end = pages, items, next, end
        self._gap, self._follow = gap, follow
        self._cursor, self._held, self._items, self._at, self._last, self._done = cursor, False, [], 0, False, False
        self._restarted, self._stalled = False, None

    def __iter__(self):
        return self

    def __next__(self):
        while True:
            if self._at < len(self._items):
                item = self._items[self._at]
                self._at += 1
                self._held = True
                return item
            if self._done or self._last:
                self._done = True
                raise StopIteration
            if self._stalled is not None:
                self._done = True
                raise ListRefusal(self._service, self._method, "stalled", self._stalled)
            try:
                page = self._read(self._cursor)
            except BaseException:
                # A follower's next step asks again from the last cursor.
                self._done = not self._follow
                raise
            outcome = getattr(page.outcome, "value", page.outcome)
            if outcome == self._gap:
                if self._restarted:
                    self._done = True
                    raise ListRefusal(self._service, self._method, "stalled", page)
                self._restarted, self._cursor = True, ""
                if self._held:
                    self._held = False
                    raise ListRestart(self._service, self._method)
                continue
            if outcome not in self._pages:
                self._done = True
                raise ListRefusal(self._service, self._method, outcome, page)
            self._items, self._at = [page] if self._items_name is None else getattr(page, self._items_name), 0
            asked, self._cursor, self._restarted = self._cursor, getattr(page, self._next), False
            self._last = not self._follow and (self._cursor == "" or (self._end is not None and getattr(page, self._end)))
            if not self._follow and not self._last and self._cursor == asked:
                self._stalled = page

    def close(self):
        """Stop the list; the next step ends it."""
        self._done = True


def _list_all(items):
    out = []
    while True:
        try:
            for item in items:
                out.append(item)
            return out
        except ListRestart:
            out = []
`

func pyListTypes(b *strings.Builder, s *Definition) {
	if hasList(s) {
		b.WriteString(pyListCommon)
	}
}

func pyList(b *strings.Builder, s *Definition, svc Service, m Method) {
	if m.List == "" {
		return
	}
	shape, err := listFields(s, m)
	if err != nil {
		panic(err) // Parsing validated every list method.
	}
	cursor := observeLocal(m, "python", "_list_cursor")
	var params, call, names []string
	for _, f := range m.Args {
		if f.Name == m.List {
			call = append(call, cursor)
			continue
		}
		params = append(params, pyServiceParam(s, f))
		call = append(call, f.Ident("python"))
		names = append(names, f.Ident("python"))
	}
	helpers := listHelperNames(m)[2]
	end := "None"
	if shape.end != nil {
		end = fmt.Sprintf("%q", shape.end.Ident("python"))
	}
	sig := strings.Join(append([]string{"self"}, params...), ", ")
	fmt.Fprintf(b, "\n    def %s(%s):\n        \"\"\"%s\"\"\"\n", helpers[2], sig, strings.Join(listPagesDoc(m, helpers[2]), "\n        "))
	fmt.Fprintf(b, "        return _ListItems(lambda %s: self.%s(%s), %q, %q, (%q,), None, %q, %s)\n", cursor, pyMethodName(m), strings.Join(call, ", "), svc.WireName, m.Name, shape.page, shape.next.Ident("python"), end)
	if shape.items.Name == "" {
		return
	}
	fmt.Fprintf(b, "\n    def %s(%s):\n        \"\"\"%s\"\"\"\n", helpers[0], sig, strings.Join(listDoc(m, helpers[0]), "\n        "))
	fmt.Fprintf(b, "        return _ListItems(lambda %s: self.%s(%s), %q, %q, (%q,), %q, %q, %s)\n", cursor, pyMethodName(m), strings.Join(call, ", "), svc.WireName, m.Name, shape.page, shape.items.Ident("python"), shape.next.Ident("python"), end)
	fmt.Fprintf(b, "\n    def %s(%s) -> %s:\n        \"\"\"%s\"\"\"\n        return _list_all(self.%s(%s))\n", helpers[1], sig, pyServiceType(s, shape.items), strings.Join(listAllDoc(m, helpers[1]), "\n        "), helpers[0], strings.Join(names, ", "))
}

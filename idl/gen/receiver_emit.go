package main

import (
	"fmt"
	"strings"
)

// The Go, Python and C++ receivers of [DEF-A14], printed from the
// received-document plan (receiver.go). They follow the C receiver
// (c_receiver.go) step for step: a handle value the document names twice is
// made non-inheritable once and closed once, entries first and the
// document's own fields last, a document naming the value of the handle it
// was read from is refused without closing that value again, and a repeated
// key is a region whose key an earlier region already used.

// receiverIn answers the plan over s, whose fields carry their backend
// carriers (enumCarriers); nil when s asks for no receiver.
func receiverIn(s *Definition) *receiver {
	r, err := receiverOf(s)
	if err != nil {
		panic("receiver: " + err.Error())
	}
	return r
}

// ---- Go -------------------------------------------------------------------

func goReceiver(b *strings.Builder, s *Definition) {
	r := receiverIn(s)
	if r == nil {
		return
	}
	doc := r.Doc.Name
	list := r.List.Ident("go")
	field := func(f Field) string { return f.Ident("go") }
	whenEnum := fieldEnum(s, r.When)
	holds := func(e string, m Member) string {
		if whenEnum.Ann["unknown"] == "refuse" && !enumAbsent(r.When) {
			return fmt.Sprintf("%s.%s == %s%s", e, field(r.When), goName(whenEnum.Name), goName(m.Name))
		}
		return fmt.Sprintf("string(%s.%s) == %q", e, field(r.When), m.WireName())
	}
	when := func(e string) string { return holds(e, r.WhenMember) }
	// A device entry is one holding device, or the member a ready pipe
	// marks: its bytes arrive in device memory.
	device := func(e string) string {
		if r.Ready != nil {
			return holds(e, r.Device) + " || " + holds(e, r.ReadyMember)
		}
		return holds(e, r.Device)
	}
	spanCheck := ""
	if r.Span != nil {
		spanCheck = fmt.Sprintf("\tif !deviceSpans%s(d) {\n\t\tr.Release()\n\t\treturn nil, &Refusal{Word: \"bad_value\"}\n\t}\n", doc)
	}
	goReadyFields, goReadyApart := "", ""
	if r.Ready != nil {
		goReadyFields = "\t// waited holds each entry's WaitPart answer once its ready pipe is read\n\t// and closed.\n\tmu     sync.Mutex\n\twaited map[int]bool\n"
		goReadyApart = " || !r.readyApart()"
		ready := field(*r.Ready)
		spanCheck += fmt.Sprintf("\tfor i := range d.%[1]s {\n\t\tif e := &d.%[1]s[i]; (%[2]s) != (e.%[3]s != nil) {\n\t\t\tr.Release()\n\t\t\treturn nil, &Refusal{Word: \"bad_value\"}\n\t\t}\n\t}\n", list, holds("e", r.ReadyMember), ready)
	}
	kindType := goType(s, r.Kind)
	kindAbsent, kindWord := "", ""
	kindEnum := fieldEnum(s, r.Kind)
	closedKind := kindEnum.Ann["unknown"] == "refuse"
	switch {
	case strings.HasPrefix(kindType, "*") && closedKind:
		kindAbsent, kindWord = "e."+field(r.Kind)+" == nil", "e."+field(r.Kind)+".String()"
	case strings.HasPrefix(kindType, "*"):
		kindAbsent, kindWord = "e."+field(r.Kind)+" == nil", "*e."+field(r.Kind)
	case closedKind:
		kindAbsent, kindWord = "!e."+field(r.Kind)+".Known()", "e."+field(r.Kind)+".String()"
	default:
		kindAbsent, kindWord = "e."+field(r.Kind)+" == \"\"", "string(e."+field(r.Kind)+")"
	}
	fmt.Fprintf(b, `
// HandleOps are the shared language runtime's handle primitives
// (idl/LANGUAGE.md DEF-A14; idl/EXCEPTIONS.md, class E2). A primitive's error
// names its refusal through HandleWord: handle, writable, size or map.
type HandleOps interface {
	// ReadDocument reads until the stream ends, at most limit bytes, and
	// closes handle in every case.
	ReadDocument(handle int64, limit int) ([]byte, error)
	// NoInherit keeps handle from the process's own children.
	NoInherit(handle int64) error
	// MapReadonly checks the object handle names against kind and maps
	// offset..offset+length read-only.
	MapReadonly(handle int64, kind string, offset, length int64) (HandleView, error)
	// Close closes handle.
	Close(handle int64)
}

// HandleView is one read-only mapping. It is an alias, so a runtime's
// primitives satisfy HandleOps without naming this package.
type HandleView = interface {
	Bytes() []byte
	Unmap()
}

// ReceiveError is a receiver's refusal: Word is document, kind_absent,
// writable, overflow, duplicate, handle, size or map. Err is the primitive's
// error, when one refused.
type ReceiveError struct {
	Word string
	Err  error
}

func (e *ReceiveError) Error() string {
	if e.Err != nil {
		return "refused: " + e.Word + ": " + e.Err.Error()
	}
	return "refused: " + e.Word
}

func (e *ReceiveError) Unwrap() error { return e.Err }

func receiveWord(err error, otherwise string) *ReceiveError {
	if w, ok := err.(interface{ HandleWord() string }); ok {
		switch word := w.HandleWord(); word {
		case "handle", "writable", "size", "map":
			return &ReceiveError{Word: word, Err: err}
		}
	}
	return &ReceiveError{Word: otherwise, Err: err}
}

// Received%[1]s is a received %[1]s and the regions it maps. Every handle the
// document names stays open until Release.
type Received%[1]s struct {
	%[1]s *%[1]s
	ops   HandleOps
	views []HandleView
	read  int64 // the document handle's value, which ReadDocument closed
%[6]s}

// Receive%[1]s reads one %[1]s of at most %[2]d bytes from handle, which it
// closes, and maps its regions read-only. A refusal is a *ReceiveError or the
// decoder's *Refusal, with every handle the document names closed.
func Receive%[1]s(handle int64, ops HandleOps) (*Received%[1]s, error) {
	data, err := ops.ReadDocument(handle, %[2]d)
	if err != nil || len(data) > %[2]d {
		return nil, &ReceiveError{Word: "document", Err: err}
	}
	d, err := Decode(data)
	if err != nil {
		return nil, err
	}
	r := &Received%[1]s{%[1]s: d, ops: ops, views: make([]HandleView, len(d.%[3]s)), read: handle}
	hs, read := r.handles()
	if read%[7]s {
		r.Release()
		return nil, &ReceiveError{Word: "handle"}
	}
	for _, h := range hs {
		if err := ops.NoInherit(h); err != nil {
			r.Release()
			return nil, receiveWord(err, "handle")
		}
	}
%[5]s	for i := range d.%[3]s {
		e := &d.%[3]s[i]
		if !(%[4]s) {
			continue
		}
`, doc, r.Limit, list, when("e"), spanCheck, goReadyFields, goReadyApart)
	if f := r.Readonly; f != nil {
		cond := "e." + field(*f)
		if strings.HasPrefix(goType(s, *f), "*") {
			cond = "e." + field(*f) + " != nil && *e." + field(*f)
		}
		fmt.Fprintf(b, "\t\tif %s {\n\t\t\tr.Release()\n\t\t\treturn nil, &ReceiveError{Word: \"writable\"}\n\t\t}\n", cond)
	}
	fmt.Fprintf(b, "\t\tif %s {\n\t\t\tr.Release()\n\t\t\treturn nil, &ReceiveError{Word: \"kind_absent\"}\n\t\t}\n", kindAbsent)
	fmt.Fprintf(b, "\t\tif e.%s > 1<<63-1-e.%s {\n\t\t\tr.Release()\n\t\t\treturn nil, &ReceiveError{Word: \"overflow\"}\n\t\t}\n", field(r.Length), field(r.Offset))
	if r.Key != nil {
		fmt.Fprintf(b, "\t\tfor k := 0; k < i; k++ {\n\t\t\tif x := &d.%s[k]; (%s) && x.%s == e.%s {\n\t\t\t\tr.Release()\n\t\t\t\treturn nil, &ReceiveError{Word: \"duplicate\"}\n\t\t\t}\n\t\t}\n",
			list, when("x"), field(*r.Key), field(*r.Key))
	}
	fmt.Fprintf(b, "\t\tv, err := ops.MapReadonly(e.%s, %s, e.%s, e.%s)\n\t\tif err != nil {\n\t\t\tr.Release()\n\t\t\treturn nil, receiveWord(err, \"map\")\n\t\t}\n\t\tr.views[i] = v\n\t}\n\treturn r, nil\n}\n",
		field(r.Handle), kindWord, field(r.Offset), field(r.Length))

	// handles: entries first, then the document's own fields, each value once.
	tail := fmt.Sprintf("\n// handles answers every handle the document names, each value once, its\n// entries first and its own fields last, the document handle's value aside,\n// and whether the document names that value.\nfunc (r *Received@DOC@) handles() (out []int64, read bool) {\n\tseen := map[int64]bool{}\n\tadd := func(h int64) {\n\t\tswitch {\n\t\tcase h == r.read:\n\t\t\tread = true\n\t\tcase !seen[h]:\n\t\t\tseen[h] = true\n\t\t\tout = append(out, h)\n\t\t}\n\t}\n\tfor i := range r.@DOC@.%[1]s {\n\t\tadd(r.@DOC@.%[1]s[i].%[2]s)\n", list, field(r.Handle))
	if r.Ready != nil {
		tail += fmt.Sprintf("\t\tif h := r.@DOC@.%[1]s[i].%[2]s; h != nil && !r.waitedOn(i) {\n\t\t\tadd(*h)\n\t\t}\n", list, field(*r.Ready))
	}
	tail += "\t}\n"
	for _, h := range r.Handles {
		tail += fmt.Sprintf("\tadd(r.@DOC@.%s)\n", field(h))
	}
	tail += "\treturn out, read\n}\n"
	if r.Span != nil {
		k, off, n := field(*r.Span), field(r.Offset), field(r.Length)
		tail += fmt.Sprintf("\n// deviceSpans@DOC@ answers whether every %[1]s entry lies inside the first\n// region of its %[2]s, after that %[2]s's earlier %[1]s entries and apart from\n// them (device_span; storage STO-N7).\n", r.Device.WireName(), r.Span.Name)
		tail += fmt.Sprintf("func deviceSpans@DOC@(d *@DOC@) bool {\n\tfor i := range d.%[1]s {\n\t\te := &d.%[1]s[i]\n\t\tif !(%[2]s) {\n\t\t\tcontinue\n\t\t}\n\t\tvar m *%[3]s\n\t\tfor k := range d.%[1]s {\n\t\t\tif x := &d.%[1]s[k]; (%[4]s) && x.%[5]s == e.%[5]s {\n\t\t\t\tm = x\n\t\t\t\tbreak\n\t\t\t}\n\t\t}\n",
			list, device("e"), r.Region.Name, when("x"), k)
		tail += fmt.Sprintf("\t\tif m == nil || e.%[1]s > m.%[1]s || e.%[2]s > m.%[1]s-e.%[1]s {\n\t\t\treturn false\n\t\t}\n\t\tfor k := 0; k < i; k++ {\n\t\t\tif x := &d.%[3]s[k]; (%[4]s) && x.%[5]s == e.%[5]s && e.%[2]s < x.%[2]s+x.%[1]s {\n\t\t\t\treturn false\n\t\t\t}\n\t\t}\n\t}\n\treturn true\n}\n",
			n, off, list, device("x"), k)
	}
	if r.Ready != nil {
		ready, key := field(*r.Ready), field(*r.Key)
		tail += fmt.Sprintf(`
// readyApart answers whether no ready pipe's value is named twice in the
// document, so WaitPart closes a value nothing else names.
func (r *Received@DOC@) readyApart() bool {
	count := map[int64]int{}
	for i := range r.@DOC@.%[1]s {
		count[r.@DOC@.%[1]s[i].%[3]s]++
		if h := r.@DOC@.%[1]s[i].%[2]s; h != nil {
			count[*h]++
		}
	}
`, list, ready, field(r.Handle))
		for _, h := range r.Handles {
			tail += fmt.Sprintf("\tcount[r.@DOC@.%s]++\n", field(h))
		}
		tail += fmt.Sprintf(`	for i := range r.@DOC@.%[1]s {
		if h := r.@DOC@.%[1]s[i].%[2]s; h != nil && count[*h] > 1 {
			return false
		}
	}
	return true
}

func (r *Received@DOC@) waitedOn(i int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.waited[i]
	return ok
}

// WaitPart waits until the bytes of every entry whose %[4]s is key are in
// place: it reads each ready pipe's one byte and closes the pipe. It answers
// true at once when none of them has a ready pipe or each was already waited
// on and filled, and false at the first pipe that ended without its byte:
// those bytes will never come and the loan has ended. It sets no timer; the
// lender's exit ends the pipes. A key no entry names is an error.
func (r *Received@DOC@) WaitPart(key string) (bool, error) {
	if r == nil || r.@DOC@ == nil {
		return false, &ReceiveError{Word: "handle"}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	named := false
	for i := range r.@DOC@.%[1]s {
		e := &r.@DOC@.%[1]s[i]
		if e.%[3]s != key {
			continue
		}
		named = true
		if e.%[2]s == nil {
			continue
		}
		filled, ok := r.waited[i]
		if !ok {
			data, err := r.ops.ReadDocument(*e.%[2]s, 1)
			if r.waited == nil {
				r.waited = map[int]bool{}
			}
			filled = err == nil && len(data) == 1
			r.waited[i] = filled
			if err != nil {
				return false, receiveWord(err, "handle")
			}
		}
		if !filled {
			return false, nil
		}
	}
	if !named {
		return false, &ReceiveError{Word: "handle"}
	}
	return true, nil
}
`, list, ready, key, r.Key.Name)
	}
	if r.Key != nil {
		tail += fmt.Sprintf("\n// Mapped answers the bytes of the region whose %[1]s is key.\nfunc (r *Received@DOC@) Mapped(key string) ([]byte, bool) {\n\tif r == nil || r.@DOC@ == nil {\n\t\treturn nil, false\n\t}\n\tfor i, v := range r.views {\n\t\tif v != nil && r.@DOC@.%[2]s[i].%[3]s == key {\n\t\t\treturn v.Bytes(), true\n\t\t}\n\t}\n\treturn nil, false\n}\n",
			r.Key.Name, list, field(*r.Key))
	} else {
		tail += "\n// Mapped answers the bytes of entry index's region.\nfunc (r *Received@DOC@) Mapped(index int) ([]byte, bool) {\n\tif r == nil || r.@DOC@ == nil || index < 0 || index >= len(r.views) || r.views[index] == nil {\n\t\treturn nil, false\n\t}\n\treturn r.views[index].Bytes(), true\n}\n"
	}
	tail += "\n// Release unmaps every region and closes every handle the document names.\n// A second call does nothing.\nfunc (r *Received@DOC@) Release() {\n\tif r == nil || r.@DOC@ == nil {\n\t\treturn\n\t}\n\tfor i, v := range r.views {\n\t\tif v != nil {\n\t\t\tv.Unmap()\n\t\t\tr.views[i] = nil\n\t\t}\n\t}\n\ths, _ := r.handles()\n\tfor _, h := range hs {\n\t\tr.ops.Close(h)\n\t}\n\tr.@DOC@ = nil\n}\n"
	b.WriteString(strings.ReplaceAll(tail, "@DOC@", doc))
}

// ---- Python ---------------------------------------------------------------

func pyReceiver(b *strings.Builder, s *Definition) {
	r := receiverIn(s)
	if r == nil {
		return
	}
	doc := snakeName(r.Doc.Name)
	list := r.List.Ident("python")
	field := func(f Field) string { return f.Ident("python") }
	holds := func(e string, m Member) string {
		return fmt.Sprintf("%s.%s == %q", e, field(r.When), m.WireName())
	}
	when := func(e string) string { return holds(e, r.WhenMember) }
	device := func(e string) string {
		if r.Ready != nil {
			return holds(e, r.Device) + " or " + holds(e, r.ReadyMember)
		}
		return holds(e, r.Device)
	}
	if r.Span != nil {
		k, off, n := field(*r.Span), field(r.Offset), field(r.Length)
		fmt.Fprintf(b, `

def _device_spans_%[1]s(d):
    """Whether every %[2]s entry lies inside the first region of its %[3]s,
    after that %[3]s's earlier %[2]s entries and apart from them
    (device_span; storage STO-N7)."""
    for i, e in enumerate(d.%[4]s):
        if not (%[5]s):
            continue
        m = next((x for x in d.%[4]s if (%[6]s) and x.%[7]s == e.%[7]s), None)
        if m is None or e.%[8]s > m.%[8]s or e.%[9]s > m.%[8]s - e.%[8]s:
            return False
        for x in d.%[4]s[:i]:
            if (%[10]s) and x.%[7]s == e.%[7]s and e.%[9]s < x.%[9]s + x.%[8]s:
                return False
    return True
`, doc, r.Device.WireName(), r.Span.Name, list, device("e"), when("x"), k, n, off, device("x"))
	}
	pyWaitedInit := ""
	if r.Ready != nil {
		pyWaitedInit = "        self._waited = {}  # each entry's wait_part answer, once its pipe is read\n"
	}
	fmt.Fprintf(b, `

class ReceiveError(Exception):
    """A receiver's refusal (idl/LANGUAGE.md DEF-A14): word is document,
    kind_absent, writable, overflow, duplicate, handle, size or map."""

    def __init__(self, word):
        super().__init__("refused: %%s" %% word)
        self.word = word


def _receive_word(err, otherwise):
    word = getattr(err, "word", None)
    if word in ("handle", "writable", "size", "map"):
        return ReceiveError(word)
    return ReceiveError(otherwise)


class Received%[1]s:
    """A received %[1]s and the regions it maps. Every handle the document
    names stays open until release(); a with block releases on exit."""

    def __init__(self, document, ops):
        self.document = document
        self._ops = ops
        self._views = [None] * len(document.%[3]s)
        self._read = None  # the document handle's value, which read_document closed
%[5]s
    def _handles(self):
        """Every handle the document names but the document handle's value."""
        return [h for h in self._named() if h != self._read]

    def _named(self):
        out = []
        for e in self.document.%[3]s:
            if e.%[4]s not in out:
                out.append(e.%[4]s)
`, r.Doc.Name, doc, list, field(r.Handle), pyWaitedInit)
	if r.Ready != nil {
		fmt.Fprintf(b, "        for i, e in enumerate(self.document.%[1]s):\n            if e.%[2]s is not None and i not in self._waited and e.%[2]s not in out:\n                out.append(e.%[2]s)\n", list, field(*r.Ready))
	}
	for _, h := range r.Handles {
		fmt.Fprintf(b, "        if self.document.%[1]s not in out:\n            out.append(self.document.%[1]s)\n", field(h))
	}
	b.WriteString("        return out\n")
	if r.Ready != nil {
		ready, key := field(*r.Ready), field(*r.Key)
		fmt.Fprintf(b, `
    def _ready_apart(self):
        """Whether no ready pipe's value is named twice in the document."""
        named = [e.%[2]s for e in self.document.%[1]s]
        named += [e.%[3]s for e in self.document.%[1]s if e.%[3]s is not None]
`, list, field(r.Handle), ready)
		for _, h := range r.Handles {
			fmt.Fprintf(b, "        named.append(self.document.%s)\n", field(h))
		}
		fmt.Fprintf(b, `        return all(named.count(e.%[2]s) == 1 for e in self.document.%[1]s if e.%[2]s is not None)

    def wait_part(self, key):
        """Wait until the bytes of every entry whose %[4]s is key are in
        place: read each ready pipe's one byte and close the pipe. True at
        once when none of them has a ready pipe or each was already waited on
        and filled; False at the first pipe that ended without its byte, so
        those bytes will never come and the loan has ended. It sets no timer;
        the lender's exit ends the pipes. Raises ReceiveError for a key no
        entry names. Call it from one thread."""
        if self.document is None:
            raise ReceiveError("handle")
        named = False
        for i, e in enumerate(self.document.%[1]s):
            if e.%[3]s != key:
                continue
            named = True
            if e.%[2]s is None:
                continue
            if i not in self._waited:
                try:
                    data = self._ops.read_document(e.%[2]s, 1)
                except Exception as err:
                    self._waited[i] = False
                    raise _receive_word(err, "handle") from err
                self._waited[i] = len(data) == 1
            if not self._waited[i]:
                return False
        if not named:
            raise ReceiveError("handle")
        return True
`, list, ready, key, r.Key.Name)
	}
	pyReadyApart := ""
	if r.Ready != nil {
		pyReadyApart = " or not received._ready_apart()"
	}
	if r.Key != nil {
		fmt.Fprintf(b, `
    def mapped(self, key):
        """The read-only memoryview of the region whose %[1]s is key, or None."""
        if self.document is None:
            return None
        for e, v in zip(self.document.%[2]s, self._views):
            if v is not None and e.%[3]s == key:
                return v.view
        return None
`, r.Key.Name, list, field(*r.Key))
	} else {
		fmt.Fprintf(b, `
    def mapped(self, index):
        """The read-only memoryview of entry index's region, or None."""
        if self.document is None or not 0 <= index < len(self._views) or self._views[index] is None:
            return None
        return self._views[index].view
`)
	}
	fmt.Fprintf(b, `
    def release(self):
        """Unmap every region and close every handle the document names."""
        if self.document is None:
            return
        for i, v in enumerate(self._views):
            if v is not None:
                v.unmap()
                self._views[i] = None
        for h in self._handles():
            self._ops.close(h)
        self.document = None

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        self.release()
        return False


def receive_%[1]s(handle, ops):
    """Read one %[2]s of at most %[3]d bytes from handle, which is closed, and
    map its regions read-only. Raises ReceiveError or Refusal, with every
    handle the document names closed."""
    try:
        data = ops.read_document(handle, %[3]d)
    except Exception as err:
        raise ReceiveError("document") from err
    if len(data) > %[3]d:
        raise ReceiveError("document")
    received = Received%[2]s(decode(data), ops)
    received._read = handle
    d = received.document
    try:
        if handle in received._named()%[7]s:
            raise ReceiveError("handle")
        for h in received._handles():
            try:
                ops.no_inherit(h)
            except Exception as err:
                raise _receive_word(err, "handle") from err
%[6]s        for i, e in enumerate(d.%[4]s):
            if not (%[5]s):
                continue
`, doc, r.Doc.Name, r.Limit, list, when("e"), pySpanCheck(r, doc), pyReadyApart)
	if f := r.Readonly; f != nil {
		fmt.Fprintf(b, "            if e.%s:\n                raise ReceiveError(\"writable\")\n", field(*f))
	}
	fmt.Fprintf(b, "            if e.%s is None or e.%s == \"\":\n                raise ReceiveError(\"kind_absent\")\n", field(r.Kind), field(r.Kind))
	fmt.Fprintf(b, "            if e.%s > (1 << 63) - 1 - e.%s:\n                raise ReceiveError(\"overflow\")\n", field(r.Length), field(r.Offset))
	if r.Key != nil {
		fmt.Fprintf(b, "            for x in d.%s[:i]:\n                if (%s) and x.%s == e.%s:\n                    raise ReceiveError(\"duplicate\")\n", list, when("x"), field(*r.Key), field(*r.Key))
	}
	fmt.Fprintf(b, `            try:
                received._views[i] = ops.map_readonly(e.%[1]s, str(e.%[2]s), e.%[3]s, e.%[4]s)
            except Exception as err:
                raise _receive_word(err, "map") from err
    except BaseException:
        received.release()
        raise
    return received
`, field(r.Handle), field(r.Kind), field(r.Offset), field(r.Length))
}

// ---- C++ ------------------------------------------------------------------

func cppReceiver(b *strings.Builder, s *Definition) {
	r := receiverIn(s)
	if r == nil {
		return
	}
	doc := r.Doc.Name
	fn := snakeName(doc)
	list := r.List.Ident("cpp")
	field := func(f Field) string { return f.Ident("cpp") }
	whenEnum := fieldEnum(s, r.When)
	holds := func(e string, m Member) string {
		if whenEnum.Ann["unknown"] == "refuse" && r.When.Omit == "never" {
			return fmt.Sprintf("%s.%s == %s::%s", e, field(r.When), upperCamelName(whenEnum.Name), upperCamelName(m.Name))
		}
		return fmt.Sprintf("%s.%s == %q", e, field(r.When), m.WireName())
	}
	when := func(e string) string { return holds(e, r.WhenMember) }
	device := func(e string) string {
		if r.Ready != nil {
			return holds(e, r.Device) + " || " + holds(e, r.ReadyMember)
		}
		return holds(e, r.Device)
	}
	kindEnum := fieldEnum(s, r.Kind)
	closedKind := kindEnum.Ann["unknown"] == "refuse"
	kindAbsent, kindWord := "", ""
	switch {
	case r.Kind.Omit != "never" && closedKind:
		kindAbsent, kindWord = "!e."+field(r.Kind)+".has_value()", "std::string(wire_name(*e."+field(r.Kind)+"))"
	case r.Kind.Omit != "never":
		kindAbsent, kindWord = "!e."+field(r.Kind)+".has_value() || e."+field(r.Kind)+"->empty()", "std::string(*e."+field(r.Kind)+")"
	case closedKind:
		kindAbsent, kindWord = "wire_name(e."+field(r.Kind)+").empty()", "std::string(wire_name(e."+field(r.Kind)+"))"
	default:
		kindAbsent, kindWord = "e."+field(r.Kind)+".empty()", "std::string(e."+field(r.Kind)+")"
	}
	cppSpanFunc, cppSpanCheck := "", ""
	if r.Span != nil {
		k, off, n := field(*r.Span), field(r.Offset), field(r.Length)
		cppSpanFunc = fmt.Sprintf(`
// Whether every %[1]s entry lies inside the first region of its %[2]s, after
// that %[2]s's earlier %[1]s entries and apart from them
// (device_span; storage STO-N7).
inline bool device_spans(const %[3]s& d) {
    for (std::size_t i = 0; i < d.%[4]s.size(); ++i) {
        const auto& e = d.%[4]s[i];
        if (!(%[5]s)) continue;
        const %[6]s* m = nullptr;
        for (const auto& x : d.%[4]s) {
            if ((%[7]s) && x.%[8]s == e.%[8]s) {
                m = &x;
                break;
            }
        }
        if (m == nullptr || e.%[9]s > m->%[9]s || e.%[10]s > m->%[9]s - e.%[9]s) return false;
        for (std::size_t k = 0; k < i; ++k) {
            const auto& x = d.%[4]s[k];
            if ((%[11]s) && x.%[8]s == e.%[8]s && e.%[10]s < x.%[10]s + x.%[9]s) return false;
        }
    }
    return true;
}
`, r.Device.WireName(), r.Span.Name, doc, list, device("e"), r.Region.Name, when("x"), k, n, off, device("x"))
		cppSpanCheck = "    if (!detail::device_spans(d)) throw Refusal(\"bad_value\", 0);\n"
	}
	cppReadyCheck, cppReadyAdd, cppReadyWait, cppWaitedMove, cppWaitedField, cppWaitedAssign := "", "", "", "", "", ""
	if r.Ready != nil {
		cppWaitedMove = "            waited_ = std::move(o.waited_);\n"
		cppWaitedField = "    // Each entry's wait_part answer: -1 before its ready pipe is read, then\n    // 1 filled or 0 ended.\n    std::vector<signed char> waited_;\n"
		cppWaitedAssign = fmt.Sprintf("    received.waited_.assign(d.%s.size(), -1);\n", list)
		ready, key := field(*r.Ready), field(*r.Key)
		cppSpanCheck += fmt.Sprintf("    for (const auto& e : d.%[1]s) {\n        if ((%[2]s) != e.%[3]s.has_value()) throw Refusal(\"bad_value\", 0);\n    }\n", list, holds("e", r.ReadyMember), ready)
		cppReadyCheck = fmt.Sprintf(`    for (std::size_t i = 0; i < d.%[1]s.size(); ++i) {
        if (!d.%[1]s[i].%[2]s.has_value()) continue;
        const std::int64_t h = *d.%[1]s[i].%[2]s;
        int count = 0;
        for (const auto& x : d.%[1]s) {
            count += (x.%[3]s == h) + (x.%[2]s.has_value() && *x.%[2]s == h);
        }
`, list, ready, field(r.Handle))
		for _, h := range r.Handles {
			cppReadyCheck += fmt.Sprintf("        count += (d.%s == h);\n", field(h))
		}
		cppReadyCheck += "        if (count > 1) throw ReceiveError(\"handle\");\n    }\n"
		cppReadyAdd = fmt.Sprintf("        for (std::size_t i = 0; i < document_.%[1]s.size(); ++i) {\n            if (document_.%[1]s[i].%[2]s.has_value() && waited_[i] < 0) add(*document_.%[1]s[i].%[2]s);\n        }\n", list, ready)
		cppReadyWait = fmt.Sprintf(`
    // Wait until the bytes of every entry whose %[4]s is key are in place:
    // read each ready pipe's one byte and close the pipe. True at once when
    // none of them has a ready pipe or each was already waited on and filled;
    // false at the first pipe that ended without its byte, so those bytes will
    // never come and the loan has ended. It sets no timer; the lender's exit
    // ends the pipes. Throws ReceiveError for a key no entry names. Call it
    // from one thread.
    bool wait_part(std::string_view key) {
        if (!live_) throw ReceiveError("handle");
        bool named = false;
        for (std::size_t i = 0; i < document_.%[1]s.size(); ++i) {
            const auto& e = document_.%[1]s[i];
            if (e.%[3]s != key) continue;
            named = true;
            if (!e.%[2]s.has_value()) continue;
            if (waited_[i] < 0) {
                unsigned char byte = 0;
                std::size_t n = 0;
                const int rc = ops_->read_document(*e.%[2]s, 1, &byte, &n);
                waited_[i] = rc == 0 && n == 1 ? 1 : 0;
                if (rc != 0) throw ReceiveError(rc == OA_HANDLE_EHANDLE ? "handle" : "document");
            }
            if (waited_[i] != 1) return false;
        }
        if (!named) throw ReceiveError("handle");
        return true;
    }
`, list, ready, key, r.Key.Name)
	}
	fmt.Fprintf(b, `
// A receiver's refusal (idl/LANGUAGE.md DEF-A14): word is document,
// kind_absent, writable, overflow, duplicate, handle, size or map.
class ReceiveError : public std::runtime_error {
public:
    explicit ReceiveError(const char* word) : std::runtime_error(std::string("refused: ") + word), word(word) {}
    const char* word;
};

// A received %[1]s and the regions it maps. Every handle the document names
// stays open until release() or destruction.
class Received%[1]s {
public:
    struct Region {
        const void* data = nullptr;
        std::uint64_t size = 0;
    };
    Received%[1]s() = default;
    Received%[1]s(const Received%[1]s&) = delete;
    Received%[1]s& operator=(const Received%[1]s&) = delete;
    Received%[1]s(Received%[1]s&& o) noexcept { *this = std::move(o); }
    Received%[1]s& operator=(Received%[1]s&& o) noexcept {
        if (this != &o) {
            release();
            document_ = std::move(o.document_);
            ops_ = o.ops_;
            views_ = std::move(o.views_);
            mapped_ = std::move(o.mapped_);
%[2]s            read_ = o.read_;
            live_ = o.live_;
            o.live_ = false;
        }
        return *this;
    }
    ~Received%[1]s() { release(); }

    const %[1]s& document() const { return document_; }
`, doc, cppWaitedMove)
	if r.Key != nil {
		fmt.Fprintf(b, `
    // The region whose %[1]s is key; empty when no region has it.
    std::optional<Region> mapped(std::string_view key) const {
        if (!live_) return std::nullopt;
        for (std::size_t i = 0; i < views_.size(); ++i) {
            if (mapped_[i] && document_.%[2]s[i].%[3]s == key) return Region{views_[i].data, views_[i].length};
        }
        return std::nullopt;
    }
`, r.Key.Name, list, field(*r.Key))
	} else {
		fmt.Fprintf(b, `
    // Entry index's region; empty when it maps none.
    std::optional<Region> mapped(std::size_t index) const {
        if (!live_ || index >= views_.size() || !mapped_[index]) return std::nullopt;
        return Region{views_[index].data, views_[index].length};
    }
`)
	}
	fmt.Fprintf(b, `
    // Unmap every region and close every handle the document names.
    void release() noexcept {
        if (!live_) return;
        live_ = false;
        for (std::size_t i = 0; i < views_.size(); ++i) {
            if (mapped_[i]) ops_->unmap(&views_[i]);
            mapped_[i] = false;
        }
        for (std::int64_t h : handles()) ops_->close(h);
    }
%[6]s
private:
    friend Received%[1]s receive_%[2]s(std::int64_t handle, const oa_handle_ops& ops);

    // Every handle the document names, each value once, entries first, the
    // document handle's value aside; *read says whether the document names it.
    std::vector<std::int64_t> handles(bool* read = nullptr) const {
        std::vector<std::int64_t> out;
        auto add = [&out, read, this](std::int64_t h) {
            if (h == read_) {
                if (read != nullptr) *read = true;
                return;
            }
            for (std::int64_t x : out) {
                if (x == h) return;
            }
            out.push_back(h);
        };
        for (const auto& e : document_.%[3]s) add(e.%[4]s);
%[5]s`, doc, fn, list, field(r.Handle), cppReadyAdd, cppReadyWait)
	for _, h := range r.Handles {
		fmt.Fprintf(b, "        add(document_.%s);\n", field(h))
	}
	fmt.Fprintf(b, `        return out;
    }

    %[1]s document_;
    const oa_handle_ops* ops_ = nullptr;
    std::vector<oa_handle_view> views_;
    std::vector<bool> mapped_;
%[10]s    std::int64_t read_ = 0;  // the document handle's value, which read_document closed
    bool live_ = false;
};

namespace detail {
inline const char* handle_word(int code, const char* otherwise) {
    switch (code) {
        case OA_HANDLE_EHANDLE: return "handle";
        case OA_HANDLE_EWRITABLE: return "writable";
        case OA_HANDLE_ESIZE: return "size";
        case OA_HANDLE_EMAP: return "map";
    }
    return otherwise;
}
%[6]s}  // namespace detail

// Read one %[1]s of at most %[3]d bytes from handle, which is closed, and map
// its regions read-only. Throws ReceiveError or Refusal, with every handle the
// document names closed.
inline Received%[1]s receive_%[2]s(std::int64_t handle, const oa_handle_ops& ops) {
    std::string buf(%[3]d, '\0');
    std::size_t n = 0;
    int rc = ops.read_document(handle, buf.size(), reinterpret_cast<unsigned char*>(&buf[0]), &n);
    if (rc != 0 || n > buf.size()) throw ReceiveError("document");
    buf.resize(n);
    Received%[1]s received;
    received.read_ = handle;
    received.document_ = decode(buf);
    received.ops_ = &ops;
    received.live_ = true;
    const %[1]s& d = received.document_;
    received.views_.assign(d.%[4]s.size(), oa_handle_view{});
    received.mapped_.assign(d.%[4]s.size(), false);
%[9]s    bool read = false;
    const std::vector<std::int64_t> named = received.handles(&read);
    if (read) throw ReceiveError("handle");
%[8]s    for (std::int64_t h : named) {
        if ((rc = ops.no_inherit(h)) != 0) throw ReceiveError(detail::handle_word(rc, "handle"));
    }
%[7]s    for (std::size_t i = 0; i < d.%[4]s.size(); ++i) {
        const auto& e = d.%[4]s[i];
        if (!(%[5]s)) continue;
`, doc, fn, r.Limit, list, when("e"), cppSpanFunc, cppSpanCheck, cppReadyCheck, cppWaitedAssign, cppWaitedField)
	if f := r.Readonly; f != nil {
		cond := "e." + field(*f)
		if f.Omit != "never" {
			cond = "e." + field(*f) + ".value_or(false)"
		}
		fmt.Fprintf(b, "        if (%s) throw ReceiveError(\"writable\");\n", cond)
	}
	fmt.Fprintf(b, "        if (%s) throw ReceiveError(\"kind_absent\");\n", kindAbsent)
	fmt.Fprintf(b, "        if (e.%s > INT64_MAX - e.%s) throw ReceiveError(\"overflow\");\n", field(r.Length), field(r.Offset))
	if r.Key != nil {
		fmt.Fprintf(b, "        for (std::size_t k = 0; k < i; ++k) {\n            const auto& x = d.%s[k];\n            if ((%s) && x.%s == e.%s) throw ReceiveError(\"duplicate\");\n        }\n", list, when("x"), field(*r.Key), field(*r.Key))
	}
	fmt.Fprintf(b, `        const std::string kind = %[1]s;
        rc = ops.map_readonly(e.%[2]s, kind.c_str(), static_cast<std::uint64_t>(e.%[3]s), static_cast<std::uint64_t>(e.%[4]s), &received.views_[i]);
        if (rc != 0) throw ReceiveError(detail::handle_word(rc, "map"));
        received.mapped_[i] = true;
    }
    return received;
}
`, kindWord, field(r.Handle), field(r.Offset), field(r.Length))
}

// pySpanCheck is the Python receiver's device_span step, empty without one.
func pySpanCheck(r *receiver, doc string) string {
	out := ""
	if r.Span != nil {
		out = "        if not _device_spans_" + doc + "(d):\n            raise Refusal(\"bad_value\", 0)\n"
	}
	if r.Ready != nil {
		out += fmt.Sprintf("        for e in d.%[1]s:\n            if (e.%[2]s == %[3]q) != (e.%[4]s is not None):\n                raise Refusal(\"bad_value\", 0)\n",
			r.List.Ident("python"), r.When.Ident("python"), r.ReadyMember.WireName(), r.Ready.Ident("python"))
	}
	return out
}

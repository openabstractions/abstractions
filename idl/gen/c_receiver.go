package main

import (
	"fmt"
	"strings"
)

// The C receiver of [DEF-A14], printed from the received-document plan
// (receiver.go). Its field names come from the plan, so a definition with a
// different document and region struct gets the same receiver over its own
// names. The handle primitives arrive as the oa_handle_ops table the C++
// header shares; both guard it with OA_HANDLE_OPS_DEFINED.

const cHandleOps = `
#ifndef OA_HANDLE_OPS_DEFINED
#define OA_HANDLE_OPS_DEFINED
// The handle primitives of the shared language runtime (idl/EXCEPTIONS.md,
// class E2). A primitive answers 0 or one of these codes.
#define OA_HANDLE_EHANDLE 1
#define OA_HANDLE_EWRITABLE 2
#define OA_HANDLE_ESIZE 3
#define OA_HANDLE_EMAP 4
#define OA_HANDLE_EDOCUMENT 5
typedef struct oa_handle_view { const void *data; uint64_t length; void *private_[2]; } oa_handle_view;
typedef struct oa_handle_ops {
    int (*read_document)(int64_t handle, size_t limit, unsigned char *buf, size_t *n);
    int (*no_inherit)(int64_t handle);
    int (*map_readonly)(int64_t handle, const char *kind, uint64_t offset, uint64_t length, oa_handle_view *out);
    void (*unmap)(oa_handle_view *view);
    void (*close)(int64_t handle);
} oa_handle_ops;
#endif
`

// cReceiverNames are the C names one receiver uses.
type cReceiverNames struct {
	doc, docType, entryType, received, region string
	list, handle, offset, length, kind, when  string
	kindField, whenField                      cField
	readonly, key, ready                      *cField
	own                                       []cField
}

func (g *cGen) receiverNames() cReceiverNames {
	r := g.r
	n := cReceiverNames{
		doc:       snakeName(r.Doc.Name),
		docType:   g.typ(r.Doc.Name),
		entryType: g.typ(r.Region.Name),
	}
	n.received = g.p + "received_" + n.doc
	n.region = g.p + "region_" + n.doc + "_"
	field := func(f Field) cField { c, _ := cFieldOf(g.s, f, 0); return c }
	n.list = field(r.List).Ident
	n.handle = field(r.Handle).Ident
	n.offset = field(r.Offset).Ident
	n.length = field(r.Length).Ident
	n.kindField = field(r.Kind)
	n.kind = n.kindField.Ident
	n.whenField = field(r.When)
	n.when = n.whenField.Ident
	if r.Readonly != nil {
		f := field(*r.Readonly)
		n.readonly = &f
	}
	if r.Key != nil {
		f := field(*r.Key)
		n.key = &f
	}
	for _, h := range r.Handles {
		n.own = append(n.own, field(h))
	}
	if r.Ready != nil {
		f := field(*r.Ready)
		n.ready = &f
	}
	return n
}

func (g *cGen) receiverDecls() {
	n := g.receiverNames()
	p := g.p
	g.b.WriteString(cHandleOps)
	g.f("\n// A received %s: the document and the regions it maps. Every handle the\n", n.doc)
	g.f("// document names stays open until %s_release.\n", n.received)
	g.f("typedef struct %s {\n    %s *document;\n    size_t offset;  // the byte a decoder refusal names\n", n.received, n.docType)
	g.f("    const oa_handle_ops *ops_;\n    struct %s *regions_;\n} %s;\n", n.region, n.received)
	g.f("\n// %sreceive_%s reads one %s of at most %d bytes from handle, which it\n", p, n.doc, n.doc, g.r.Limit)
	g.f("// closes, maps its regions read-only and answers 0, or a word code with every\n")
	g.f("// handle the document names closed, handle's own value aside, and *out empty.\n")
	g.f("int %sreceive_%s(int64_t handle, const oa_handle_ops *ops, %s *out);\n", p, n.doc, n.received)
	if n.key != nil {
		g.f("// %s_mapped answers 1 and the region whose %s is key, or 0.\n", n.received, n.key.Name)
		g.f("int %s_mapped(const %s *received, const char *key, const void **data, uint64_t *length);\n", n.received, n.received)
	} else {
		g.f("// %s_mapped answers 1 and the region of entry index, or 0.\n", n.received)
		g.f("int %s_mapped(const %s *received, size_t index, const void **data, uint64_t *length);\n", n.received, n.received)
	}
	if n.ready != nil {
		g.f("// %s_wait_part waits until the bytes of every entry whose %s is key are\n", n.received, n.key.Name)
		g.f("// in place: it reads each ready pipe's one byte and closes the pipe. It\n")
		g.f("// answers 1 at once when none of them has a ready pipe or each was already\n")
		g.f("// waited on and filled, 0 at the first pipe that ended without its byte (those\n")
		g.f("// bytes will never come and the loan has ended), and -1 for a key no entry\n")
		g.f("// names or a pipe it could not read. It sets no timer; the lender's exit ends\n// the pipes. Call it from one thread.\n")
		g.f("int %s_wait_part(%s *received, const char *key);\n", n.received, n.received)
	}
	g.f("// %s_release unmaps every region and closes every handle the document names.\n", n.received)
	g.f("void %s_release(%s *received);\n", n.received, n.received)
}

// eachHandle prints body once for each distinct handle the document names,
// entries first and the document's own fields last, with h_ the handle.
// regions, when not empty, names the region array whose waited entries'
// ready pipes wait_part has already closed.
func (g *cGen) eachHandle(n cReceiverNames, d, ind, body, regions string) {
	g.f("%s{\n%s    size_t i_, k_;\n%s    int named_;\n%s    int64_t h_;\n", ind, ind, ind, ind)
	g.f("%s    for (i_ = 0; i_ < %s->%s_count; i_++) {\n", ind, d, n.list)
	g.f("%s        h_ = %s->%s[i_].%s;\n", ind, d, n.list, n.handle)
	g.f("%s        for (k_ = 0; k_ < i_ && %s->%s[k_].%s != h_; k_++) {\n%s        }\n", ind, d, n.list, n.handle, ind)
	g.f("%s        if (k_ == i_) {\n%s%s        }\n%s    }\n", ind, indent(body, ind+"            "), ind, ind)
	// A ready value already named by an entry's handle or an earlier
	// entry's ready is acted on once.
	isReady := func(x string) string {
		return fmt.Sprintf("%s->%s[%s].has_%s && %s->%s[%s].%s == h_", d, n.list, x, n.ready.Ident, d, n.list, x, n.ready.Ident)
	}
	if n.ready != nil {
		g.f("%s    for (i_ = 0; i_ < %s->%s_count; i_++) {\n", ind, d, n.list)
		skip := ""
		if regions != "" {
			skip = fmt.Sprintf(" || (%s != NULL && %s[i_].waited)", regions, regions)
		}
		g.f("%s        if (!%s->%s[i_].has_%s%s) continue;\n", ind, d, n.list, n.ready.Ident, skip)
		g.f("%s        h_ = %s->%s[i_].%s;\n%s        named_ = 0;\n", ind, d, n.list, n.ready.Ident, ind)
		g.f("%s        for (k_ = 0; k_ < %s->%s_count; k_++) {\n%s            if (%s->%s[k_].%s == h_ || (k_ < i_ && %s)) named_ = 1;\n%s        }\n", ind, d, n.list, ind, d, n.list, n.handle, isReady("k_"), ind)
		g.f("%s        if (!named_) {\n%s%s        }\n%s    }\n", ind, indent(body, ind+"            "), ind, ind)
	}
	for j, own := range n.own {
		g.f("%s    h_ = %s->%s;\n%s    named_ = 0;\n", ind, d, own.Ident, ind)
		g.f("%s    for (k_ = 0; k_ < %s->%s_count; k_++) {\n%s        if (%s->%s[k_].%s == h_) named_ = 1;\n%s    }\n", ind, d, n.list, ind, d, n.list, n.handle, ind)
		if n.ready != nil {
			g.f("%s    for (k_ = 0; k_ < %s->%s_count; k_++) {\n%s        if (%s) named_ = 1;\n%s    }\n", ind, d, n.list, ind, isReady("k_"), ind)
		}
		for _, earlier := range n.own[:j] {
			g.f("%s    if (%s->%s == h_) named_ = 1;\n", ind, d, earlier.Ident)
		}
		g.f("%s    if (!named_) {\n%s%s    }\n", ind, indent(body, ind+"        "), ind)
	}
	g.f("%s    (void)named_;\n%s}\n", ind, ind)
}

// indent prefixes every line of body with ind.
func indent(body, ind string) string {
	lines := strings.SplitAfter(body, "\n")
	var b strings.Builder
	for _, l := range lines {
		if l != "" {
			b.WriteString(ind + l)
		}
	}
	return b.String()
}

func (g *cGen) receiverBody() {
	n := g.receiverNames()
	p, P := g.p, g.P
	waited := ""
	if n.ready != nil {
		waited = "    int waited;  // 1 filled or 2 ended, once wait_part read the ready pipe\n"
	}
	g.f("\nstruct %s {\n    oa_handle_view view;\n    int mapped;\n%s};\n", n.region, waited)
	g.f("\nstatic inline int %shandle_word_%s_(int code, int otherwise) {\n    switch (code) {\n", p, n.doc)
	g.f("    case OA_HANDLE_EHANDLE:\n        return %sWORD_HANDLE;\n    case OA_HANDLE_EWRITABLE:\n        return %sWORD_WRITABLE;\n", P, P)
	g.f("    case OA_HANDLE_ESIZE:\n        return %sWORD_SIZE;\n    case OA_HANDLE_EMAP:\n        return %sWORD_MAP;\n    }\n    return otherwise;\n}\n", P, P)

	// The conditions step 4 reads off one entry e_.
	holds := func(e string, m Member) string {
		if n.whenField.Kind == "closed" {
			return fmt.Sprintf("%s.%s == %s", e, n.when, g.member(n.whenField.Enum, m))
		}
		w := m.WireName()
		return fmt.Sprintf("%skey_(&%s.%s, %s, %d)", p, e, n.when, cQuote(w), len(w))
	}
	isRegion := func(e string) string { return holds(e, g.r.WhenMember) }
	device := func(e string) string {
		if g.r.Ready != nil {
			return holds(e, g.r.Device) + " || " + holds(e, g.r.ReadyMember)
		}
		return holds(e, g.r.Device)
	}

	if g.r.Span != nil {
		k := n.key.Ident
		same := fmt.Sprintf("x_->%s.length == e_->%s.length && memcmp(x_->%s.data, e_->%s.data, e_->%s.length) == 0", k, k, k, k, k)
		g.f("\n// Whether every %s entry lies inside the first region of its %s, after\n", g.r.Device.WireName(), g.r.Span.Name)
		g.f("// that %s's earlier %s entries and apart from them\n// (device_span; storage STO-N7).\n", g.r.Span.Name, g.r.Device.WireName())
		g.f("static inline int %sdevice_spans_%s_(const %s *d) {\n    size_t i, k;\n", p, n.doc, n.docType)
		g.f("    for (i = 0; i < d->%s_count; i++) {\n        const %s *e_ = &d->%s[i];\n        const %s *m_ = NULL;\n", n.list, n.entryType, n.list, n.entryType)
		g.f("        if (!(%s)) continue;\n", device("(*e_)"))
		g.f("        for (k = 0; k < d->%s_count; k++) {\n            const %s *x_ = &d->%s[k];\n", n.list, n.entryType, n.list)
		g.f("            if ((%s) && %s) {\n                m_ = x_;\n                break;\n            }\n        }\n", isRegion("(*x_)"), same)
		g.f("        if (m_ == NULL || e_->%s > m_->%s || e_->%s > m_->%s - e_->%s) return 0;\n", n.length, n.length, n.offset, n.length, n.length)
		g.f("        for (k = 0; k < i; k++) {\n            const %s *x_ = &d->%s[k];\n", n.entryType, n.list)
		g.f("            if ((%s) && %s && e_->%s < x_->%s + x_->%s) return 0;\n        }\n    }\n    return 1;\n}\n", device("(*x_)"), same, n.offset, n.offset, n.length)
	}

	g.f("\n// read is the document handle's value, which read_document closed, or NULL.\n")
	g.f("static inline void %sdrop_%s_(const oa_handle_ops *ops, %s *d, struct %s *regions, const int64_t *read) {\n", p, n.doc, n.docType, n.region)
	g.f("    if (regions != NULL) {\n        size_t i;\n        for (i = 0; i < d->%s_count; i++) {\n            if (regions[i].mapped) ops->unmap(&regions[i].view);\n        }\n        free(regions);\n    }\n", n.list)
	g.eachHandle(n, "d", "    ", "if (read == NULL || h_ != *read) ops->close(h_);\n", "regions")
	g.f("    %s_free(d);\n}\n", n.docType)

	g.f("\nint %sreceive_%s(int64_t handle, const oa_handle_ops *ops, %s *out) {\n", p, n.doc, n.received)
	g.f("    unsigned char *buf;\n    size_t n = 0, i, k;\n    int rc, word = 0;\n    %s *d = NULL;\n    struct %s *regions = NULL;\n", n.docType, n.region)
	g.f("    (void)k;\n    memset(out, 0, sizeof *out);\n")
	g.f("    if ((buf = (unsigned char *)malloc(%d)) == NULL) {\n        ops->close(handle);\n        return %sENOMEM;\n    }\n", g.r.Limit, P)
	g.f("    // 1. read_document closes handle in every case.\n")
	g.f("    rc = ops->read_document(handle, %d, buf, &n);\n", g.r.Limit)
	g.f("    if (rc != 0 || n > %d) {\n        free(buf);\n        return %sWORD_DOCUMENT;\n    }\n", g.r.Limit, P)
	g.f("    // 2. The definition's own decoder.\n")
	g.f("    rc = %s_from_json(buf, n, &d, &out->offset);\n    free(buf);\n    if (rc != 0) return rc;\n", n.docType)
	g.f("    // 3. A document naming the value of handle, which read_document closed, is\n    // refused; every handle it names leaves the inheritable set.\n")
	g.eachHandle(n, "d", "    ", fmt.Sprintf("if (h_ == handle) {\n    word = %sWORD_HANDLE;\n    goto refused;\n}\n", P), "")
	if n.ready != nil {
		g.f("    // No ready pipe's value is named twice, so wait_part closes a value\n    // nothing else names.\n")
		g.f("    for (i = 0; i < d->%s_count; i++) {\n        int64_t h_;\n        int count_ = 0;\n", n.list)
		g.f("        if (!d->%s[i].has_%s) continue;\n        h_ = d->%s[i].%s;\n", n.list, n.ready.Ident, n.list, n.ready.Ident)
		g.f("        for (k = 0; k < d->%s_count; k++) {\n", n.list)
		g.f("            count_ += d->%s[k].%s == h_;\n            count_ += d->%s[k].has_%s && d->%s[k].%s == h_;\n        }\n", n.list, n.handle, n.list, n.ready.Ident, n.list, n.ready.Ident)
		for _, own := range n.own {
			g.f("        count_ += d->%s == h_;\n", own.Ident)
		}
		g.f("        if (count_ > 1) {\n            word = %sWORD_HANDLE;\n            goto refused;\n        }\n    }\n", P)
	}
	g.eachHandle(n, "d", "    ", fmt.Sprintf("if ((rc = ops->no_inherit(h_)) != 0) {\n    word = %shandle_word_%s_(rc, %sWORD_HANDLE);\n    goto refused;\n}\n", p, n.doc, P), "")
	if g.r.Span != nil {
		g.f("    // device_span: a key's device entries ascend, are disjoint and lie in its region.\n")
		g.f("    if (!%sdevice_spans_%s_(d)) {\n        word = %sWORD_BAD_VALUE;\n        goto refused;\n    }\n", p, n.doc, P)
	}
	if n.ready != nil {
		g.f("    // map_ready: a ready pipe exactly on the entries it marks.\n")
		g.f("    for (i = 0; i < d->%s_count; i++) {\n        const %s *e_ = &d->%s[i];\n", n.list, n.entryType, n.list)
		g.f("        if (!(%s) != !e_->has_%s) {\n            word = %sWORD_BAD_VALUE;\n            goto refused;\n        }\n    }\n", holds("(*e_)", g.r.ReadyMember), n.ready.Ident, P)
	}
	g.f("    if (d->%s_count != 0 && (regions = (struct %s *)calloc(d->%s_count, sizeof *regions)) == NULL) {\n        word = %sENOMEM;\n        goto refused;\n    }\n", n.list, n.region, n.list, P)
	g.f("    // 4. Each region, in order.\n")
	g.f("    for (i = 0; i < d->%s_count; i++) {\n        const %s *e_ = &d->%s[i];\n", n.list, n.entryType, n.list)
	g.f("        if (!(%s)) continue;\n", isRegion("(*e_)"))
	if n.readonly != nil {
		cond := "e_->" + n.readonly.Ident
		if n.readonly.Presence == "flag" {
			cond = "e_->has_" + n.readonly.Ident + " && " + cond
		}
		g.f("        if (%s) {\n            word = %sWORD_WRITABLE;\n            goto refused;\n        }\n", cond, P)
	}
	kindWord := "e_->" + n.kind + ".data"
	if n.kindField.Kind == "closed" {
		kindWord = g.typ(n.kindField.Enum.Name) + "_word(e_->" + n.kind + ")"
	}
	switch n.kindField.Presence {
	case "flag":
		g.f("        if (!e_->has_%s) {\n            word = %sWORD_KIND_ABSENT;\n            goto refused;\n        }\n", n.kind, P)
	case "zero":
		absent := "e_->" + n.kind + " == 0"
		if n.kindField.Kind == "open" {
			absent = "e_->" + n.kind + ".length == 0"
		}
		g.f("        if (%s) {\n            word = %sWORD_KIND_ABSENT;\n            goto refused;\n        }\n", absent, P)
	}
	g.f("        if (e_->%s > INT64_MAX - e_->%s) {\n            word = %sWORD_OVERFLOW;\n            goto refused;\n        }\n", n.length, n.offset, P)
	if n.key != nil {
		k := n.key.Ident
		g.f("        for (k = 0; k < i; k++) {\n            const %s *x_ = &d->%s[k];\n", n.entryType, n.list)
		g.f("            if ((%s) && x_->%s.length == e_->%s.length && memcmp(x_->%s.data, e_->%s.data, e_->%s.length) == 0) {\n", isRegion("(*x_)"), k, k, k, k, k)
		g.f("                word = %sWORD_DUPLICATE;\n                goto refused;\n            }\n        }\n", P)
	}
	g.f("        rc = ops->map_readonly(e_->%s, %s, (uint64_t)e_->%s, (uint64_t)e_->%s, &regions[i].view);\n", n.handle, kindWord, n.offset, n.length)
	g.f("        if (rc != 0) {\n            word = %shandle_word_%s_(rc, %sWORD_MAP);\n            goto refused;\n        }\n        regions[i].mapped = 1;\n    }\n", p, n.doc, P)
	g.f("    out->document = d;\n    out->ops_ = ops;\n    out->regions_ = regions;\n    return 0;\n")
	g.f("refused:\n    // 5. Unmap what was mapped and close every other handle the document names.\n")
	g.f("    %sdrop_%s_(ops, d, regions, &handle);\n    return word;\n}\n", p, n.doc)

	if n.key != nil {
		k := n.key.Ident
		g.f("\nint %s_mapped(const %s *received, const char *key, const void **data, uint64_t *length) {\n", n.received, n.received)
		g.f("    size_t i, n;\n    if (received == NULL || received->document == NULL || received->regions_ == NULL || key == NULL) return 0;\n    n = strlen(key);\n")
		g.f("    for (i = 0; i < received->document->%s_count; i++) {\n        const %s *e_ = &received->document->%s[i];\n", n.list, n.entryType, n.list)
		g.f("        if (received->regions_[i].mapped && e_->%s.length == n && memcmp(e_->%s.data, key, n) == 0) {\n", k, k)
	} else {
		g.f("\nint %s_mapped(const %s *received, size_t index, const void **data, uint64_t *length) {\n", n.received, n.received)
		g.f("    size_t i = index;\n    if (received == NULL || received->document == NULL || received->regions_ == NULL) return 0;\n")
		g.f("    {\n        if (i < received->document->%s_count && received->regions_[i].mapped) {\n", n.list)
	}
	g.f("            if (data != NULL) *data = received->regions_[i].view.data;\n            if (length != NULL) *length = received->regions_[i].view.length;\n            return 1;\n        }\n    }\n    return 0;\n}\n")

	if n.ready != nil {
		k := n.key.Ident
		g.f("\nint %s_wait_part(%s *received, const char *key) {\n", n.received, n.received)
		g.f("    size_t i, n;\n    int named = 0;\n    if (received == NULL || received->document == NULL || key == NULL) return -1;\n    n = strlen(key);\n")
		g.f("    for (i = 0; i < received->document->%s_count; i++) {\n        const %s *e_ = &received->document->%s[i];\n", n.list, n.entryType, n.list)
		g.f("        if (e_->%s.length != n || memcmp(e_->%s.data, key, n) != 0) continue;\n        named = 1;\n", k, k)
		g.f("        if (!e_->has_%s) continue;\n", n.ready.Ident)
		g.f("        if (received->regions_ == NULL) return -1;\n")
		g.f("        if (!received->regions_[i].waited) {\n            unsigned char byte_ = 0;\n            size_t got_ = 0;\n")
		g.f("            int rc = received->ops_->read_document(e_->%s, 1, &byte_, &got_);\n", n.ready.Ident)
		g.f("            received->regions_[i].waited = rc == 0 && got_ == 1 ? 1 : 2;\n            if (rc != 0) return -1;\n        }\n")
		g.f("        if (received->regions_[i].waited != 1) return 0;\n    }\n    return named ? 1 : -1;\n}\n")
	}
	g.f("\nvoid %s_release(%s *received) {\n", n.received, n.received)
	g.f("    if (received == NULL || received->document == NULL) return;\n")
	g.f("    %sdrop_%s_(received->ops_, received->document, received->regions_, NULL);\n    memset(received, 0, sizeof *received);\n}\n", p, n.doc)
}

package main

import "strings"

func (g *cGen) importHeaders() {
	used := usedIncludes(g.s)
	for _, imp := range g.s.Imports {
		if used[imp.Alias] {
			g.f("#include <%s/rec.h>\n", strings.ReplaceAll(namespaceFor(imp.Def.Namespaces, "c"), ".", "/"))
		}
	}
	if len(used) > 0 {
		g.f("\n")
	}
}

func (g *cGen) recordCodec(op, name string) string {
	return g.p + op + "_" + snakeName(name) + "_"
}

func (g *cGen) unknownEnum(name, value string) string {
	if _, imported := g.s.ForeignEnums[name]; imported {
		return g.typ(name) + "_word(" + value + ") == NULL"
	}
	return "!" + g.typ(name) + "_known_(" + value + ")"
}

// Nested records use the owner's codec and the consumer's arena. Generated
// implementations can live in separate translation units.
func (g *cGen) nestedCodecDecls(st Struct) {
	t := g.typ(st.Name)
	g.f("int %s_read_at_(const unsigned char *buf, size_t len, size_t *pos, size_t *offset, int depth, int limit, void *arena, void *(*alloc)(void *, size_t), %s *v);\n", t, t)
	g.f("int %s_write_at_(char **data, size_t *len, size_t *cap, int *failed, const %s *v, int depth);\n", t, t)
}

func (g *cGen) nestedCodecBodies(st Struct) {
	t := g.typ(st.Name)
	g.f(`
int %[1]s_read_at_(const unsigned char *buf, size_t len, size_t *pos, size_t *offset, int depth, int limit, void *arena, void *(*alloc)(void *, size_t), %[1]s *v) {
    %[2]sreader_ r;
    int e;
    memset(&r, 0, sizeof r);
    r.buf = buf;
    r.len = len;
    r.pos = *pos;
    r.offset = *offset;
    r.depth = depth;
    r.limit = limit < %[3]d ? limit : %[3]d;
    r.arena = arena;
    r.alloc = alloc;
    e = %[4]s(&r, v);
    *pos = r.pos;
    *offset = r.offset;
    return e;
}

int %[1]s_write_at_(char **data, size_t *len, size_t *cap, int *failed, const %[1]s *v, int depth) {
    %[2]sout_ o = {*data, *len, *cap, *failed};
    int e;
    if (depth >= %[3]d) return %[2]scode_("depth_exceeded");
    e = %[5]s(&o, v, depth);
    *data = o.data;
    *len = o.len;
    *cap = o.cap;
    *failed = o.failed;
    return e;
}
`, t, g.p, g.s.Encoding.DepthLimit, g.recordCodec("read", st.Name), g.recordCodec("write", st.Name))
}

func (g *cGen) nestedImportBodies() {
	names := foreignNames(g.s)
	if len(names) == 0 {
		return
	}
	g.f(`
static inline void *%[1]salloc_nested_(void *arena, size_t len) {
    return %[1]salloc_((%[1]sreader_ *)arena, len);
}
`, g.p)
	for _, name := range names {
		imp := g.s.Foreign[name]
		g.f(`
static inline int %[1]s(%[2]sreader_ *r, %[3]s *v) {
    int limit = r->limit == 0 ? %[4]d : r->limit;
    int e = %[3]s_read_at_(r->buf, r->len, &r->pos, &r->offset, r->depth, limit, r, %[2]salloc_nested_, v);
    const char *word = %[5]sword(e);
    return word == NULL ? e : %[2]scode_(word);
}

static inline int %[6]s(%[2]sout_ *o, const %[3]s *v, int depth) {
    int e = %[3]s_write_at_(&o->data, &o->len, &o->cap, &o->failed, v, depth);
    const char *word = %[5]sword(e);
    return word == NULL ? e : %[2]scode_(word);
}
`, g.recordCodec("read", name), g.p, g.typ(name), g.s.Encoding.DepthLimit, cPrefix(imp.Def), g.recordCodec("write", name))
	}
}

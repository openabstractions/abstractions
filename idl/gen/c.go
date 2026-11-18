package main

import (
	"fmt"
	"strconv"
	"strings"
)

// The C backend writes one C99 header per definition: the record types, the
// JSON codec and, for a document that declares receive, the generated
// receiver of [DEF-A14]. It is records only. Services, clients and
// dispatchers belong to the other backends, so a definition's services are
// left out of the header and gen --backends says so.
//
// Names. Every identifier carries the namespace as a prefix, its dots written
// as underscores: abstraction.storage.loan gives abstraction_storage_loan_ for
// types and functions and ABSTRACTION_STORAGE_LOAN_ for macros. A definition
// without a namespace uses rec_. Records and enums take the snake_case form of
// their names, enum members and constants the upper-case form.
//
// Layout. The header is single-file in the stb style: declarations always,
// definitions only in the one translation unit that defines
// <PREFIX>IMPLEMENTATION before including it.
//
// Memory. A decoded record is one arena: the record, its strings (each with a
// terminating NUL beyond its length) and its lists live in blocks the arena
// owns, and <prefix><record>_free releases all of it. A record an application
// builds for encoding is its own, and the encoder only reads it. An encoder's
// output is one malloc block the caller releases with free.

// cBackend stays out of backends, the list the every-backend tests walk with
// definitions from the whole profile, most of which the C records profile
// refuses. gen and gen --backends reach it through generatorBackends.
var cBackend = backend{"c", "c/rec.h", genC, cHeaderImports, true, false, false}

// generatorBackends is every backend gen accepts by name, in the order gen
// --backends lists them.
func generatorBackends() []backend {
	return append(append([]backend(nil), backends...), cBackend)
}

// cHeaderImports are the standard headers a C header includes, and nothing
// else: generated C describes bytes, and the operating system arrives through
// the injected oa_handle_ops table.
var cHeaderImports = []string{"stddef.h", "stdint.h", "stdlib.h", "string.h"}

// cKeywords are C99's keywords and the names C11 and C23 reserve.
var cKeywords = map[string]bool{}

func init() {
	for _, k := range strings.Fields("auto break case char const continue default do double else enum extern float for goto if inline int long register restrict return short signed sizeof static struct switch typedef union unsigned void volatile while bool true false alignas alignof nullptr static_assert thread_local typeof typeof_unqual constexpr") {
		cKeywords[k] = true
	}
}

// cPrefix is the identifier prefix a definition's C names carry.
func cPrefix(s *Definition) string {
	ns := namespaceFor(s.Namespaces, "c")
	if ns == "" {
		return "rec_"
	}
	return strings.ReplaceAll(ns, ".", "_") + "_"
}

// cField is one record field as the C backend lays it out.
type cField struct {
	Field
	Ident    string // the member name
	Kind     string // string i32 i64 bool closed open struct structs closeds strings
	Enum     *Enum  // the vocabulary of a closed or open enum field or list
	Elem     string // the record a struct or structs field carries
	Presence string // never, flag (has_<ident>), pointer (NULL absent) or zero
	Bit      uint64
}

// validateCBackend refuses every feature the C records profile does not
// carry, naming the feature, before anything is emitted.
func validateCBackend(s *Definition) error {
	switch {
	case s.Proto != nil:
		return fmt.Errorf("the c backend does not generate the protocol envelope; it carries records, the JSON codec and the receiver")
	case s.Vocab != nil:
		return fmt.Errorf("the c backend does not generate vocabulary derivation ([DEF-A8])")
	case s.ConfigCatalogue != "":
		return fmt.Errorf("the c backend does not generate config catalogues")
	case s.Encoding.EscapeNonASCII():
		return fmt.Errorf("the c backend writes escape = \"minimal\" only; escape = \"ascii\" is not implemented")
	case s.Timestamps():
		return fmt.Errorf("the c backend does not read or write timestamp grammars ([DEF-G1])")
	case hasBinary(s):
		return fmt.Errorf("c binary generation is not implemented")
	}
	for _, c := range s.Consts {
		switch c.Type {
		case "i32", "i64", "string", "list<string>", "list<i32>":
		default:
			return fmt.Errorf("the c backend does not generate const %s %s", c.Type, c.Name)
		}
	}
	for _, en := range s.Enums {
		if keys := en.MemberAnn(); len(keys) > 0 {
			return fmt.Errorf("enum %s: the c backend does not emit per-member annotation tables (%s)", en.Name, strings.Join(keys, ", "))
		}
	}
	for _, st := range s.Structs {
		switch {
		case st.PreservesUnknown():
			return fmt.Errorf("struct %s: the c backend does not preserve unknown fields", st.Name)
		case st.maxEncoded() > 0:
			return fmt.Errorf("struct %s: the c backend does not enforce max_encoded", st.Name)
		case st.Ann["chunk"] == "true":
			return fmt.Errorf("struct %s: the c backend does not generate chunk records", st.Name)
		case st.CodecDepthLimit > 0:
			return fmt.Errorf("struct %s: the c backend does not carry copied-record depth limits", st.Name)
		case len(st.Fields) > 64:
			return fmt.Errorf("struct %s has %d fields; the c backend reads at most 64", st.Name, len(st.Fields))
		}
		for _, f := range st.Fields {
			if _, err := cFieldOf(s, f, 0); err != nil {
				return fmt.Errorf("struct %s: %w", st.Name, err)
			}
		}
	}
	if _, err := cStructOrder(s); err != nil {
		return err
	}
	r, err := receiverOf(s)
	if err != nil {
		return err
	}
	if r != nil {
		for _, w := range s.Words() {
			if contains(receiverWords, w) {
				return fmt.Errorf("the definition declares %s, which is also a receiver word; the c backend numbers both in one list", w)
			}
		}
	}
	return cNameCollisions(s, r)
}

func cFieldOf(s *Definition, f Field, i int) (cField, error) {
	out := cField{Field: f, Bit: 1 << uint(i)}
	out.Ident = f.Ann["c.name"]
	if out.Ident == "" {
		out.Ident = snakeName(f.Name)
	}
	if cKeywords[out.Ident] {
		out.Ident += "_"
	}
	if f.Ann["service_raw"] != "" {
		return out, fmt.Errorf("field %s: the c backend does not carry service_raw fields", f.Name)
	}
	for _, c := range f.Checks {
		if c.Element != "" && c.Element != "[]" {
			return out, fmt.Errorf("field %s: the c backend checks list elements only", f.Name)
		}
	}
	if en := s.Enum(f.Type); en != nil {
		out.Enum = en
		out.Kind = "open"
		if en.Ann["unknown"] == "refuse" {
			out.Kind = "closed"
		}
	} else if en := s.Enum(listElement(f.Type)); en != nil {
		out.Enum = en
		out.Kind = "opens"
		if en.Ann["unknown"] == "refuse" {
			out.Kind = "closeds"
		}
	} else if e := s.Repeated(f.Type); e != "" {
		out.Kind, out.Elem = "structs", e
	} else if s.IsStruct(f.Type) {
		out.Kind, out.Elem = "struct", f.Type
	} else {
		switch f.Type {
		case "string", "i32", "i64", "bool":
			out.Kind = f.Type
		case "list<string>":
			out.Kind = "strings"
		default:
			return out, fmt.Errorf("field %s: the c backend does not encode %s", f.Name, f.Type)
		}
	}
	switch {
	case f.Omit == "never":
		out.Presence = "never"
	case f.Omit == "absent" && out.Kind == "struct":
		out.Presence = "pointer"
	case f.Omit == "absent" && (out.Kind == "i32" || out.Kind == "i64" || out.Kind == "bool" || out.Kind == "closed" || out.Kind == "open"):
		out.Presence = "flag"
	default:
		// A string omitted when absent is absent when empty, as in Go.
		out.Presence = "zero"
	}
	return out, nil
}

func cFields(s *Definition, st Struct) []cField {
	out := make([]cField, len(st.Fields))
	for i, f := range st.Fields {
		out[i], _ = cFieldOf(s, f, i)
	}
	return out
}

// cStructOrder answers the records so that each follows every record it holds
// by value, and refuses a record that holds itself by value.
func cStructOrder(s *Definition) ([]Struct, error) {
	var out []Struct
	state := map[string]int{}
	var visit func(st Struct) error
	visit = func(st Struct) error {
		switch state[st.Name] {
		case 1:
			return fmt.Errorf("struct %s holds itself by value; the c backend lays records out by value", st.Name)
		case 2:
			return nil
		}
		state[st.Name] = 1
		for _, f := range st.Fields {
			if _, imported := s.Foreign[f.Type]; s.IsStruct(f.Type) && !imported && f.Omit == "never" {
				if err := visit(*s.Struct(f.Type)); err != nil {
					return err
				}
			}
		}
		state[st.Name] = 2
		out = append(out, st)
		return nil
	}
	for _, st := range s.Structs {
		if err := visit(st); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// cNameCollisions refuses a definition two of whose declarations would take
// one C name.
func cNameCollisions(s *Definition, r *receiver) error {
	p := cPrefix(s)
	P := strings.ToUpper(p)
	seen := map[string]string{}
	add := func(name, what string) error {
		if other, ok := seen[name]; ok {
			return fmt.Errorf("the c backend names %s and %s both %s", other, what, name)
		}
		seen[name] = what
		return nil
	}
	fixed := []string{"string", "word"}
	for _, n := range fixed {
		if err := add(p+n, "the runtime's "+n); err != nil {
			return err
		}
	}
	for _, n := range []string{"ENOMEM", "IMPLEMENTATION", "REC_H"} {
		if err := add(P+n, "the runtime's "+n); err != nil {
			return err
		}
	}
	for _, w := range s.Words() {
		if err := add(P+"WORD_"+strings.ToUpper(w), "refusal "+w); err != nil {
			return err
		}
	}
	if r != nil {
		for _, w := range receiverWords {
			if err := add(P+"WORD_"+strings.ToUpper(w), "receiver word "+w); err != nil {
				return err
			}
		}
		doc := snakeName(r.Doc.Name)
		for _, n := range []string{"receive_" + doc, "received_" + doc, "received_" + doc + "_mapped", "received_" + doc + "_release"} {
			if err := add(p+n, "the receiver's "+n); err != nil {
				return err
			}
		}
	}
	for _, en := range s.Enums {
		n := snakeName(en.Name)
		for _, x := range []string{n, n + "_word", n + "_parse"} {
			if err := add(p+x, "enum "+en.Name); err != nil {
				return err
			}
		}
		for _, m := range en.Members {
			if err := add(P+screamingName(en.Name)+"_"+screamingName(m.Name), "member "+en.Name+"."+m.Name); err != nil {
				return err
			}
		}
	}
	for _, st := range s.Structs {
		n := snakeName(st.Name)
		names := []string{n, n + "_from_json", n + "_to_json", n + "_free", n + "_read_at_", n + "_write_at_"}
		if st.Name == s.Document {
			names = append(names, "decode_"+n, "encode_"+n)
		}
		for _, x := range names {
			if err := add(p+x, "struct "+st.Name); err != nil {
				return err
			}
		}
		members := map[string]string{}
		for _, f := range cFields(s, st) {
			own := []string{f.Ident}
			switch {
			case f.Presence == "flag":
				own = append(own, "has_"+f.Ident)
			case strings.HasSuffix(f.Kind, "s") && f.Kind != "struct":
				own = append(own, f.Ident+"_count")
			}
			for _, m := range own {
				if other, ok := members[m]; ok {
					return fmt.Errorf("struct %s: the c backend names fields %s and %s both %s", st.Name, other, f.Name, m)
				}
				members[m] = f.Name
			}
		}
	}
	for _, c := range s.Consts {
		names := []string{P + screamingName(c.Name)}
		if strings.HasPrefix(c.Type, "list<") {
			names = append(names, p+snakeName(c.Name), P+screamingName(c.Name)+"_COUNT")
		}
		for _, x := range names {
			if err := add(x, "const "+c.Name); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateCServices(s *Definition) error {
	if len(s.Services) > 0 && s.NoIPC {
		return fmt.Errorf("c --no-ipc service interface generation is not implemented")
	}
	return nil
}

// genC emits the header, or the reason the definition is outside the C
// records profile.
func genC(s *Definition) (string, error) {
	s = importCarriers(s)
	if err := validateCBackend(s); err != nil {
		return "", err
	}
	g := &cGen{s: s, p: cPrefix(s)}
	g.P = strings.ToUpper(g.p)
	r, _ := receiverOf(s)
	g.r = r
	return g.emit(), nil
}

type cGen struct {
	s    *Definition
	p, P string
	r    *receiver
	b    strings.Builder
}

func (g *cGen) f(format string, args ...any) { fmt.Fprintf(&g.b, format, args...) }

func (g *cGen) typ(name string) string {
	if imp, ok := g.s.Foreign[name]; ok {
		return cPrefix(imp.Def) + snakeName(imp.Name)
	}
	if imp, ok := g.s.ForeignEnums[name]; ok {
		return cPrefix(imp.Def) + snakeName(imp.Name)
	}
	return g.p + snakeName(name)
}

func (g *cGen) member(en *Enum, m Member) string {
	return g.P + screamingName(en.Name) + "_" + screamingName(m.Name)
}

func (g *cGen) words() []string {
	w := g.s.Words()
	if g.r != nil {
		w = append(w, receiverWords...)
	}
	return w
}

func cQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c < 0x20 || c >= 0x7f:
			fmt.Fprintf(&b, "\\%03o", c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func cInt64(v string) string {
	if v == "-9223372036854775808" {
		return "INT64_MIN"
	}
	return "INT64_C(" + v + ")"
}

func (g *cGen) emit() string {
	s, p, P := g.s, g.p, g.P
	doc := snakeName(s.Document)
	g.f("// The records of %s as C99: types, the JSON codec", namespaceOrRec(s))
	if g.r != nil {
		g.f(" and the receiver")
	}
	g.f(".\n//\n")
	g.f("// Every name carries the prefix %s, and every macro %s.\n", p, P)
	g.f("// Declarations are always visible. Definitions compile in the one\n")
	g.f("// translation unit that defines %sIMPLEMENTATION before the include.\n//\n", P)
	g.f("// A function answers 0, %sENOMEM when an allocation failed, or a\n", P)
	g.f("// word code %sWORD_<WORD>, whose text %sword returns. A decoded\n", P, p)
	g.f("// record is one arena holding the record, its strings (NUL-terminated\n")
	g.f("// beyond their length) and its lists, and %s<record>_free releases it.\n", p)
	g.f("// An encoder writes one malloc block the caller releases with free, and\n")
	g.f("// only reads the record it is given.\n\n")
	g.f("#ifndef %sREC_H\n#define %sREC_H\n\n#include <stddef.h>\n#include <stdint.h>\n\n", P, P)
	g.importHeaders()
	g.f("#ifdef __cplusplus\nextern \"C\" {\n#endif\n\n")
	g.f("#define %sENOMEM (-1)\n\n", P)
	for i, w := range g.words() {
		g.f("#define %sWORD_%s %d\n", P, strings.ToUpper(w), i+1)
	}
	g.f("\n// %sword is the text of a word code, and NULL for any other value.\nconst char *%sword(int code);\n\n", p, p)
	g.f("// A string is length bytes at data. A decoded string is followed by a NUL.\ntypedef struct %sstring {\n    const char *data;\n    size_t length;\n} %sstring;\n", p, p)
	g.consts()
	g.enums()
	order, _ := cStructOrder(s)
	g.f("\n")
	for _, st := range s.Structs {
		g.f("typedef struct %s %s;\n", g.typ(st.Name), g.typ(st.Name))
	}
	for _, st := range order {
		g.record(st)
	}
	g.f("\n")
	for _, st := range s.Structs {
		t := g.typ(st.Name)
		g.f("int %s_from_json(const void *in, size_t n, %s **out, size_t *offset);\n", t, t)
		g.f("int %s_to_json(const %s *v, char **out, size_t *n);\n", t, t)
		g.f("void %s_free(%s *v);\n", t, t)
		g.nestedCodecDecls(st)
	}
	t := g.typ(s.Document)
	if s.Document != "" {
		g.f("\n// %sdecode_%s reads one document; on a refusal *offset is the byte it names.\n", p, doc)
		g.f("int %sdecode_%s(const void *in, size_t n, %s **out, size_t *offset);\n", p, doc, t)
		g.f("// %sencode_%s writes one document", p, doc)
		if s.Encoding.TrailingNewline() {
			g.f(" with its terminating newline")
		}
		g.f(".\nint %sencode_%s(const %s *v, char **out, size_t *n);\n", p, doc, t)
	}
	if g.r != nil {
		g.receiverDecls()
	}
	g.f("\n#ifdef __cplusplus\n}\n#endif\n\n#endif  // %sREC_H\n", P)
	g.f("\n#ifdef %sIMPLEMENTATION\n#ifndef %sIMPLEMENTED\n#define %sIMPLEMENTED\n\n#include <stdlib.h>\n#include <string.h>\n", P, P, P)
	g.f("\nstatic const char *const %swords_[] = {", p)
	for i, w := range g.words() {
		if i > 0 {
			g.f(", ")
		}
		g.f("%q", w)
	}
	g.f("};\n")
	runtime := cRuntime
	for {
		start := strings.Index(runtime, "#if @DUPKEYS@\n")
		if start < 0 {
			break
		}
		end := strings.Index(runtime, "#endif // @DUPKEYS@\n")
		if s.Encoding.RefuseDuplicateKeys() {
			runtime = runtime[:start] + runtime[start+len("#if @DUPKEYS@\n"):end] + runtime[end+len("#endif // @DUPKEYS@\n"):]
		} else {
			runtime = runtime[:start] + runtime[end+len("#endif // @DUPKEYS@\n"):]
		}
	}
	g.b.WriteString(strings.NewReplacer(
		"@p", p, "@P", P,
		"@DEPTH@", strconv.Itoa(s.Encoding.DepthLimit),
		"@INDENT@", strconv.Itoa(s.Encoding.Indent),
	).Replace(runtime))
	g.constBodies()
	g.enumBodies()
	g.nestedImportBodies()
	for _, st := range s.Structs {
		g.f("static inline int %sread_%s_(%sreader_ *r, %s *v);\n", p, snakeName(st.Name), p, g.typ(st.Name))
		g.f("static inline int %swrite_%s_(%sout_ *o, const %s *v, int depth);\n", p, snakeName(st.Name), p, g.typ(st.Name))
	}
	for _, st := range s.Structs {
		g.reader(st)
	}
	for _, st := range s.Structs {
		g.writer(st)
	}
	for _, st := range s.Structs {
		g.entries(st)
		g.nestedCodecBodies(st)
	}
	if s.Document != "" {
		g.f("\nint %sdecode_%s(const void *in, size_t n, %s **out, size_t *offset) {\n    return %s_from_json(in, n, out, offset);\n}\n", p, doc, t, t)
		g.f("\nint %sencode_%s(const %s *v, char **out, size_t *n) {\n", p, doc, t)
		if s.Encoding.TrailingNewline() {
			g.f("    return %sencode_root_(v, %swrite_%s_thunk_, 1, out, n);\n}\n", p, p, doc)
		} else {
			g.f("    return %s_to_json(v, out, n);\n}\n", t)
		}
	}
	if g.r != nil {
		g.receiverBody()
	}
	g.f("\n#undef %srefuse\n\n#endif  // %sIMPLEMENTED\n#endif  // %sIMPLEMENTATION\n", p, P, P)
	return g.b.String()
}

func namespaceOrRec(s *Definition) string {
	if ns := namespaceFor(s.Namespaces, "c"); ns != "" {
		return ns
	}
	return "this definition"
}

func (g *cGen) consts() {
	if len(g.s.Consts) == 0 {
		return
	}
	g.f("\n")
	for _, c := range g.s.Consts {
		name := g.P + screamingName(c.Name)
		switch c.Type {
		case "i32":
			g.f("#define %s ((int32_t)%d)\n", name, c.Ints[0])
		case "i64":
			g.f("#define %s %s\n", name, cInt64(strconv.FormatInt(c.Ints[0], 10)))
		case "string":
			g.f("#define %s %s\n", name, cQuote(c.Strings[0]))
		case "list<string>":
			g.f("#define %s_COUNT %d\nextern const char *const %s%s[%d];\n", name, len(c.Strings), g.p, snakeName(c.Name), max(len(c.Strings), 1))
		case "list<i32>":
			g.f("#define %s_COUNT %d\nextern const int32_t %s%s[%d];\n", name, len(c.Ints), g.p, snakeName(c.Name), max(len(c.Ints), 1))
		}
	}
}

func (g *cGen) constBodies() {
	for _, c := range g.s.Consts {
		switch c.Type {
		case "list<string>":
			var items []string
			for _, v := range c.Strings {
				items = append(items, cQuote(v))
			}
			if len(items) == 0 {
				items = []string{"NULL"}
			}
			g.f("\nconst char *const %s%s[%d] = {%s};\n", g.p, snakeName(c.Name), max(len(c.Strings), 1), strings.Join(items, ", "))
		case "list<i32>":
			var items []string
			for _, v := range c.Ints {
				items = append(items, strconv.FormatInt(v, 10))
			}
			if len(items) == 0 {
				items = []string{"0"}
			}
			g.f("\nconst int32_t %s%s[%d] = {%s};\n", g.p, snakeName(c.Name), max(len(c.Ints), 1), strings.Join(items, ", "))
		}
	}
}

func (g *cGen) enums() {
	for _, en := range g.s.Enums {
		t := g.typ(en.Name)
		g.f("\n")
		if en.Ann["unknown"] == "refuse" {
			g.f("// %s is a closed vocabulary; 0 is no member.\ntypedef enum %s {\n", t, t)
			for i, m := range en.Members {
				g.f("    %s = %d,\n", g.member(&en, m), i+1)
			}
			g.f("} %s;\n", t)
			g.f("// %s_word is a member's wire word, and NULL for any other value.\nconst char *%s_word(%s v);\n", t, t, t)
			g.f("// %s_parse answers 1 and sets *out when the n bytes at s are a wire word.\nint %s_parse(const char *s, size_t n, %s *out);\n", t, t, t)
			continue
		}
		g.f("// %s is an open vocabulary, carried as a string; these are its known words.\n", t)
		for _, m := range en.Members {
			g.f("#define %s %s\n", g.member(&en, m), cQuote(m.WireName()))
		}
	}
}

func (g *cGen) enumBodies() {
	for _, en := range g.s.Enums {
		if en.Ann["unknown"] != "refuse" {
			continue
		}
		t := g.typ(en.Name)
		var words []string
		for _, m := range en.Members {
			words = append(words, cQuote(m.WireName()))
		}
		g.f("\nstatic const char *const %s_words_[] = {%s};\n", t, strings.Join(words, ", "))
		g.f("\nstatic inline int %s_known_(%s v) {\n    return (int)v >= 1 && (int)v <= %d;\n}\n", t, t, len(en.Members))
		g.f("\nconst char *%s_word(%s v) {\n    return %s_known_(v) ? %s_words_[(int)v - 1] : NULL;\n}\n", t, t, t, t)
		g.f("\nint %s_parse(const char *s, size_t n, %s *out) {\n    int i;\n    for (i = 0; i < %d; i++) {\n", t, t, len(en.Members))
		g.f("        if (strlen(%s_words_[i]) == n && (n == 0 || memcmp(%s_words_[i], s, n) == 0)) {\n            *out = (%s)(i + 1);\n            return 1;\n        }\n    }\n    return 0;\n}\n", t, t, t)
	}
}

func (g *cGen) ctype(f cField) string {
	switch f.Kind {
	case "string", "open":
		return g.p + "string"
	case "i32":
		return "int32_t"
	case "i64":
		return "int64_t"
	case "bool":
		return "int"
	case "closed":
		return g.typ(f.Enum.Name)
	case "struct":
		if f.Presence == "pointer" {
			return g.typ(f.Elem) + " *"
		}
		return g.typ(f.Elem)
	case "structs":
		return g.typ(f.Elem) + " *"
	case "closeds":
		return g.typ(f.Enum.Name) + " *"
	}
	return g.p + "string *"
}

func (g *cGen) record(st Struct) {
	g.f("\n")
	g.b.WriteString(structDoc(st, "// "))
	g.f("struct %s {\n", g.typ(st.Name))
	for _, f := range cFields(g.s, st) {
		if f.Presence == "flag" {
			g.f("    int has_%s;\n", f.Ident)
		}
		t := g.ctype(f)
		sep := " "
		if strings.HasSuffix(t, "*") {
			sep = ""
		}
		g.f("    %s%s%s;\n", t, sep, f.Ident)
		if f.Kind == "structs" || f.Kind == "closeds" || f.Kind == "opens" || f.Kind == "strings" {
			g.f("    size_t %s_count;\n", f.Ident)
		}
	}
	if len(st.Fields) == 0 {
		g.f("    char unused_;\n")
	}
	g.f("};\n")
}

// cSize is the quantity a length check measures.
func cSize(f cField, e string) string {
	switch f.Kind {
	case "string", "open":
		return e + ".length"
	}
	return e + "_count"
}

// checks prints a record's declared constraints in declaration order, as
// [DEF-A11] lowers them, refusing with ret(word).
func (g *cGen) checks(st Struct, ret func(word string) string) {
	fields := cFields(g.s, st)
	byName := map[string]cField{}
	for _, f := range fields {
		byName[f.Name] = f
	}
	for _, c := range lowerChecks(st) {
		f := byName[c.Field.Name]
		e := "v->" + f.Ident
		if c.Element != "" {
			g.f("    {\n        size_t i_;\n        for (i_ = 0; i_ < v->%s_count; i_++) {\n            const %sstring *x_ = &v->%s[i_];\n", f.Ident, g.p, f.Ident)
			g.boundOrPattern(c, "(*x_)", false, ret, "            ")
			g.f("        }\n    }\n")
			continue
		}
		switch c.Kind {
		case checkEquals:
			g.f("    if ((int64_t)%s != %s) return %s;\n", e, cInt64(c.Value), ret(c.Word))
		default:
			if f.Presence == "flag" {
				g.f("    if (v->has_%s) {\n", f.Ident)
				g.boundOrPattern(c, e, false, ret, "        ")
				g.f("    }\n")
				continue
			}
			g.boundOrPattern(c, e, f.Presence != "never" && !zeroInside(c), ret, "    ")
		}
	}
}

func (g *cGen) boundOrPattern(c check, e string, optional bool, ret func(string) string, ind string) {
	act := ret(c.Word)
	if c.Kind == checkPattern {
		g.f("%s{\n%s    size_t i_;\n%s    for (i_ = 0; i_ < %s.length; i_++) {\n%s        const unsigned char c_ = (unsigned char)%s.data[i_];\n", ind, ind, ind, e, ind, e)
		var bad string
		switch c.Class {
		case "no_control":
			bad = fmt.Sprintf("c_ < 0x20 || c_ == 0x7f || (c_ == 0xc2 && i_ + 1 < %[1]s.length && (unsigned char)%[1]s.data[i_ + 1] >= 0x80 && (unsigned char)%[1]s.data[i_ + 1] <= 0x9f)", e)
		case "ascii_name":
			bad = "!((c_ >= 'a' && c_ <= 'z') || (c_ >= 'A' && c_ <= 'Z') || (c_ >= '0' && c_ <= '9') || c_ == '_' || c_ == '.' || c_ == '-')"
		case "ascii_lower_token":
			bad = "!((c_ >= 'a' && c_ <= 'z') || (c_ >= '0' && c_ <= '9') || c_ == ':' || c_ == '_' || c_ == '.' || c_ == '-')"
		case "request_key":
			bad = requestKeyInvalidByte("c_")
		}
		g.f("%s        if (%s) return %s;\n%s    }\n%s}\n", ind, bad, act, ind, ind)
		return
	}
	var n string
	var lit func(string) string
	if c.Kind == checkRange {
		n = "(int64_t)" + e
		lit = cInt64
	} else {
		f := cField{Kind: "strings"}
		if strings.HasPrefix(e, "(*") || c.Field.Type == "string" {
			f.Kind = "string"
		}
		n = "(uint64_t)" + cSize(f, e)
		lit = func(v string) string { return "UINT64_C(" + v + ")" }
	}
	var parts []string
	if c.Min != "" {
		parts = append(parts, n+" < "+lit(c.Min))
	}
	if c.Max != "" {
		parts = append(parts, n+" > "+lit(c.Max))
	}
	cond := strings.Join(parts, " || ")
	if optional {
		if len(parts) > 1 {
			cond = "(" + cond + ")"
		}
		cond = n + " != 0 && " + cond
	}
	g.f("%sif (%s) return %s;\n", ind, cond, act)
}

// reader prints a record's decoder, statement for statement the Go reader's
// order, so the same input reaches the same word at the same byte.
func (g *cGen) reader(st Struct) {
	p := g.p
	name := snakeName(st.Name)
	fields := cFields(g.s, st)
	g.f("\nstatic inline int %sread_%s_(%sreader_ *r, %s *v) {\n", p, name, p, g.typ(st.Name))
	g.f("    uint64_t seen = 0;\n    %sstring key;\n    int e;\n", p)
	for _, f := range fields {
		if f.Kind == "closeds" {
			g.f("    size_t i_;\n")
			break
		}
	}
	g.f("    (void)seen;\n    memset(v, 0, sizeof *v);\n")
	g.f("    if (%sat_(r) != '{') return %srefuse(\"wrong_type\");\n", p, p)
	g.f("    if ((e = %senter_(r)) != 0) return e;\n    r->pos++;\n    %sws_(r);\n", p, p)
	g.f("    if (%sat_(r) != '}') {\n        for (;;) {\n            %sws_(r);\n", p, p)
	g.f("            if (%sat_(r) != '\"') return %srefuse(\"malformed\");\n", p, p)
	g.f("            if ((e = %sstr_(r, &key)) != 0) return e;\n            %sws_(r);\n", p, p)
	g.f("            if (%sat_(r) != ':') return %srefuse(\"malformed\");\n            r->pos++;\n            %sws_(r);\n", p, p, p)
	g.f("            ")
	for _, f := range fields {
		g.f("if (%skey_(&key, %s, %d)) {\n", p, cQuote(f.Name), len(f.Name))
		g.f("                if (seen & UINT64_C(%d)) return %srefuse(\"duplicate_field\");\n                seen |= UINT64_C(%d);\n", f.Bit, p, f.Bit)
		g.read(f)
		g.f("            } else ")
	}
	g.f("{\n")
	if st.RefuseUnknown() {
		g.f("                return %srefuse(\"unknown_field\");\n", p)
	} else {
		g.f("                if ((e = %sskip_value_(r)) != 0) return e;\n", p)
	}
	g.f("            }\n            %sws_(r);\n            if (%sat_(r) != ',') break;\n            r->pos++;\n        }\n    }\n", p, p)
	g.f("    if (%sat_(r) != '}') return %srefuse(\"malformed\");\n    r->pos++;\n    r->depth--;\n", p, p)
	var req uint64
	for _, f := range fields {
		if f.Presence == "never" {
			req |= f.Bit
		}
	}
	if req != 0 {
		g.f("    if ((seen & UINT64_C(%d)) != UINT64_C(%d)) return %srefuse(\"missing_field\");\n", req, req, p)
	}
	g.checks(st, func(w string) string { return p + "refuse(" + strconv.Quote(w) + ")" })
	g.f("    return 0;\n}\n")
}

func (g *cGen) read(f cField) {
	p := g.p
	e := "v->" + f.Ident
	try := func(call string) { g.f("                if ((e = %s) != 0) return e;\n", call) }
	switch f.Kind {
	case "string", "open":
		try(p + "str_(r, &" + e + ")")
	case "i32":
		g.f("                {\n                    int64_t x_;\n                    if ((e = %sint_(r, INT64_C(-2147483648), INT64_C(2147483647), &x_)) != 0) return e;\n                    %s = (int32_t)x_;\n                }\n", p, e)
	case "i64":
		try(p + "int_(r, INT64_MIN, INT64_MAX, &" + e + ")")
	case "bool":
		try(p + "bool_(r, &" + e + ")")
	case "closed":
		g.f("                if ((e = %sstr_(r, &key)) != 0) return e;\n", p)
		g.f("                if (!%s_parse(key.data, key.length, &%s)) return %srefuse(\"bad_enum\");\n", g.typ(f.Enum.Name), e, p)
	case "struct":
		if f.Presence == "pointer" {
			g.f("                if ((%s = (%s *)%salloc_(r, sizeof *%s)) == NULL) return %sENOMEM;\n", e, g.typ(f.Elem), p, e, g.P)
			try(g.recordCodec("read", f.Elem) + "(r, " + e + ")")
		} else {
			try(g.recordCodec("read", f.Elem) + "(r, &" + e + ")")
		}
	case "structs":
		g.f("                {\n                    size_t cap_ = 0;\n")
		g.f("                    if (%sat_(r) != '[') return %srefuse(\"wrong_type\");\n", p, p)
		g.f("                    if ((e = %senter_(r)) != 0) return e;\n                    r->pos++;\n                    %sws_(r);\n", p, p)
		g.f("                    if (%sat_(r) != ']') {\n                        for (;;) {\n                            %sws_(r);\n", p, p)
		g.f("                            if ((%s = (%s *)%sgrow_(r, %s, &cap_, %s_count, sizeof *%s)) == NULL) return %sENOMEM;\n", e, g.typ(f.Elem), p, e, e, e, g.P)
		g.f("                            if ((e = %s(r, &%s[%s_count])) != 0) return e;\n", g.recordCodec("read", f.Elem), e, e)
		g.f("                            %s_count++;\n                            %sws_(r);\n                            if (%sat_(r) != ',') break;\n                            r->pos++;\n                        }\n                    }\n", e, p, p)
		g.f("                    if (%sat_(r) != ']') return %srefuse(\"malformed\");\n                    r->pos++;\n                    r->depth--;\n                }\n", p, p)
	case "strings", "opens":
		try(p + "strs_(r, &" + e + ", &" + e + "_count)")
	case "closeds":
		g.f("                {\n                    %sstring *words_;\n                    size_t n_;\n", p)
		g.f("                    if ((e = %sstrs_(r, &words_, &n_)) != 0) return e;\n", p)
		g.f("                    if (n_ > 0 && (%s = (%s *)%salloc_(r, n_ * sizeof *%s)) == NULL) return %sENOMEM;\n", e, g.typ(f.Enum.Name), p, e, g.P)
		g.f("                    for (i_ = 0; i_ < n_; i_++) {\n                        if (!%s_parse(words_[i_].data, words_[i_].length, &%s[i_])) return %srefuse(\"bad_enum\");\n                    }\n", g.typ(f.Enum.Name), e, p)
		g.f("                    %s_count = n_;\n                }\n", e)
	}
	if f.Presence == "flag" {
		g.f("                v->has_%s = 1;\n", f.Ident)
	}
}

// present is the condition under which an optional field is written.
func (g *cGen) present(f cField) string {
	e := "v->" + f.Ident
	switch f.Presence {
	case "flag":
		return "v->has_" + f.Ident
	case "pointer":
		return e + " != NULL"
	}
	switch f.Kind {
	case "string", "open":
		return e + ".length != 0"
	case "i32", "i64", "closed":
		return e + " != 0"
	case "bool":
		return e
	}
	return e + "_count != 0"
}

// writer prints a record's encoder: its checks in Go's order, then the
// members in declaration order with Go's separators and indentation.
func (g *cGen) writer(st Struct) {
	p := g.p
	name := snakeName(st.Name)
	fields := cFields(g.s, st)
	g.f("\nstatic inline int %swrite_%s_(%sout_ *o, const %s *v, int depth) {\n    int first = 1;\n    int e = 0;\n", p, name, p, g.typ(st.Name))
	for _, f := range fields {
		if f.Kind == "structs" || f.Kind == "closeds" {
			g.f("    size_t i_;\n")
			break
		}
	}
	g.f("    (void)e;\n")
	g.checks(st, func(w string) string { return p + "code_(" + strconv.Quote(w) + ")" })
	for _, f := range fields {
		e := "v->" + f.Ident
		switch {
		case f.Kind == "closed" && f.Presence == "never":
			g.f("    if (%s) return %scode_(\"bad_enum\");\n", g.unknownEnum(f.Enum.Name, e), p)
		case f.Kind == "closed":
			g.f("    if (%s && %s) return %scode_(\"bad_enum\");\n", g.present(f), g.unknownEnum(f.Enum.Name, e), p)
		case f.Kind == "closeds":
			g.f("    for (i_ = 0; i_ < %s_count; i_++) {\n        if (%s) return %scode_(\"bad_enum\");\n    }\n", e, g.unknownEnum(f.Enum.Name, e+"[i_]"), p)
		}
	}
	g.f("    %sputc_(o, '{');\n", p)
	for _, f := range fields {
		ind := "    "
		if f.Presence != "never" {
			g.f("    if (%s) {\n", g.present(f))
			ind = "        "
		}
		g.f("%sif (!first) %sputc_(o, ',');\n%sfirst = 0;\n", ind, p, ind)
		g.f("%s%sputc_(o, '\\n');\n%s%spad_(o, depth + 1);\n", ind, p, ind, p)
		g.f("%s%sputn_(o, %s, %d);\n", ind, p, cQuote(strconv.Quote(f.Name)+": "), len(strconv.Quote(f.Name))+2)
		g.value(f, ind)
		if f.Presence != "never" {
			g.f("    }\n")
		}
	}
	g.f("    if (!first) {\n        %sputc_(o, '\\n');\n        %spad_(o, depth);\n    }\n    %sputc_(o, '}');\n    return 0;\n}\n", p, p, p)
}

func (g *cGen) value(f cField, ind string) {
	p := g.p
	e := "v->" + f.Ident
	switch f.Kind {
	case "string", "open":
		g.f("%s%sesc_(o, %s.data, %s.length);\n", ind, p, e, e)
	case "i32", "i64":
		g.f("%s%snum_(o, (int64_t)%s);\n", ind, p, e)
	case "bool":
		g.f("%sif (%s) %sputn_(o, \"true\", 4);\n%selse %sputn_(o, \"false\", 5);\n", ind, e, p, ind, p)
	case "closed":
		g.f("%s{\n%s    const char *w_ = %s_word(%s);\n%s    %sesc_(o, w_, strlen(w_));\n%s}\n", ind, ind, g.typ(f.Enum.Name), e, ind, p, ind)
	case "struct":
		if f.Presence == "pointer" {
			g.f("%sif ((e = %s(o, %s, depth + 1)) != 0) return e;\n", ind, g.recordCodec("write", f.Elem), e)
		} else {
			g.f("%sif ((e = %s(o, &%s, depth + 1)) != 0) return e;\n", ind, g.recordCodec("write", f.Elem), e)
		}
	case "strings", "opens":
		g.f("%s%swrite_strs_(o, %s, %s_count, depth + 1);\n", ind, p, e, e)
	case "structs", "closeds":
		g.f("%sif (%s_count == 0) {\n%s    %sputn_(o, \"[]\", 2);\n%s} else {\n", ind, e, ind, p, ind)
		g.f("%s    %sputn_(o, \"[\\n\", 2);\n%s    for (i_ = 0; i_ < %s_count; i_++) {\n%s        %spad_(o, depth + 2);\n", ind, p, ind, e, ind, p)
		if f.Kind == "structs" {
			g.f("%s        if ((e = %s(o, &%s[i_], depth + 2)) != 0) return e;\n", ind, g.recordCodec("write", f.Elem), e)
		} else {
			g.f("%s        %sesc_(o, %s_word(%s[i_]), strlen(%s_word(%s[i_])));\n", ind, p, g.typ(f.Enum.Name), e, g.typ(f.Enum.Name), e)
		}
		g.f("%s        if (i_ + 1 < %s_count) %sputc_(o, ',');\n%s        %sputc_(o, '\\n');\n%s    }\n", ind, e, p, ind, p, ind)
		g.f("%s    %spad_(o, depth + 1);\n%s    %sputc_(o, ']');\n%s}\n", ind, p, ind, p, ind)
	}
}

// entries prints a record's public codec: from_json, to_json and free.
func (g *cGen) entries(st Struct) {
	p := g.p
	t := g.typ(st.Name)
	name := snakeName(st.Name)
	g.f("\nint %s_from_json(const void *in, size_t n, %s **out, size_t *offset) {\n", t, t)
	g.f("    %sreader_ state;\n    %sreader_ *r = &state;\n    %s *v;\n    int e;\n", p, p, t)
	g.f("    memset(r, 0, sizeof *r);\n    r->buf = (const unsigned char *)in;\n    r->len = in == NULL ? 0 : n;\n    *out = NULL;\n")
	g.f("    if ((v = (%s *)%salloc_(r, sizeof *v)) == NULL) return %sENOMEM;\n", t, p, g.P)
	g.f("    %sws_(r);\n    e = %sread_%s_(r, v);\n", p, p, name)
	g.f("    if (e == 0) {\n        %sws_(r);\n        if (r->pos < r->len) e = %srefuse(\"trailing_bytes\");\n    }\n", p, p)
	g.f("    if (e != 0) {\n        %sfree_blocks_(r->first);\n        if (offset != NULL) *offset = r->offset;\n        return e;\n    }\n    *out = v;\n    return 0;\n}\n", p)
	g.f("\nstatic int %swrite_%s_thunk_(%sout_ *o, const void *v, int depth) {\n    return %swrite_%s_(o, (const %s *)v, depth);\n}\n", p, name, p, p, name, t)
	g.f("\nint %s_to_json(const %s *v, char **out, size_t *n) {\n    return %sencode_root_(v, %swrite_%s_thunk_, 0, out, n);\n}\n", t, t, p, p, name)
	g.f("\nvoid %s_free(%s *v) {\n    %sfree_root_(v);\n}\n", t, t, p)
}

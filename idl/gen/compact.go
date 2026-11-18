package main

// The thrift_compact encoding ([DEF-E10]): Apache Thrift's compact protocol,
// OA's internal encoding of an engine's channel (architect ruling 2026-12-12,
// engine interface, rulings 8 and 10). compact_service.go emits the handlers
// an engine author implements.
// This file holds the parse rules and the model both emitters read;
// compact_go.go and compact_cpp.go emit the codecs.

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Compact protocol type codes (Apache Thrift TCompactProtocol).
const (
	ctBoolTrue  = 1
	ctBoolFalse = 2
	ctI32       = 5
	ctI64       = 6
	ctBinary    = 8
	ctList      = 9
	ctStruct    = 12
)

// compactDepthLimit is the deepest struct nesting a compact reader accepts,
// skipped unknown fields included.
const compactDepthLimit = 64

// compactWords are the refusal words of every compact reader, in the order
// a reader can meet them.
var compactWords = []string{"malformed", "wrong_type", "duplicate_field", "unknown_field", "missing_field", "bad_enum", "bad_value", "depth_exceeded", "trailing_bytes", "frame_too_large"}

func (p *parser) compactEncoding() error {
	if err := p.want("{"); err != nil {
		return err
	}
	if !p.at("}") {
		return fmt.Errorf("line %d: thrift_compact takes no properties; Apache Thrift's compact protocol fixes every byte", p.peek().line)
	}
	p.i++
	p.def.Encoding = Encoding{Kind: "thrift_compact", DepthLimit: compactDepthLimit}
	return nil
}

// compactField is one field as both compact emitters see it.
type compactField struct {
	Field
	kind    string // bool i32 i64 string binary enum struct list
	elem    string // a list's element kind
	typ     string // the named type of an enum or struct, or a list's element
	foreign string // include alias of typ, or ""
	min     string // range or length lower bound, "" when open
	max     string // range or length upper bound, "" when open
	// elemMin and elemMax bound each string element of a list, from the
	// element's typedef; "" when open.
	elemMin, elemMax string
	// refuseUnknown is an enum's unknown = "refuse": its reader refuses a
	// number it has no member for.
	refuseUnknown bool
}

func (f compactField) optionalPointer() bool {
	return f.Omit == "absent" && f.kind != "list"
}

func (f compactField) wire() int {
	switch f.kind {
	case "bool":
		return ctBoolTrue
	case "i32", "enum":
		return ctI32
	case "i64":
		return ctI64
	case "string", "binary":
		return ctBinary
	case "list":
		return ctList
	}
	return ctStruct
}

func compactElemWire(kind string) int {
	return compactField{kind: kind}.wire()
}

// compactKind classifies one type spelling for the compact emitters.
func compactKind(s *Definition, t string) (kind, typ, foreign string, err error) {
	switch t {
	case "bool", "i32", "i64", "string", "binary":
		return t, "", "", nil
	}
	alias, local, qualified := strings.Cut(t, ".")
	if !qualified {
		local = t
	}
	owner := s
	if qualified {
		owner = nil
		for _, imp := range s.Imports {
			if imp.Alias == alias {
				owner = imp.Def
			}
		}
		if owner == nil {
			return "", "", "", fmt.Errorf("%s names no include", t)
		}
		if !owner.Encoding.Compact() {
			return "", "", "", fmt.Errorf("%s comes from a definition that is not thrift_compact", t)
		}
		foreign = alias
	}
	if owner.Enum(local) != nil {
		return "enum", local, foreign, nil
	}
	if owner.byName[local] != nil {
		return "struct", local, foreign, nil
	}
	return "", "", "", fmt.Errorf("this encoding does not carry %s", t)
}

func compactFields(s *Definition, st Struct) ([]compactField, error) {
	out := make([]compactField, 0, len(st.Fields))
	for _, f := range st.Fields {
		cf := compactField{Field: f}
		if e := listElement(f.Type); e != "" {
			kind, typ, foreign, err := compactKind(s, e)
			if err != nil {
				return nil, fmt.Errorf("line %d: %s: %w", f.Line, f.Name, err)
			}
			if kind == "bool" {
				return nil, fmt.Errorf("line %d: %s: list<bool> has two spellings in Thrift's compact implementations; carry a list<i32>", f.Line, f.Name)
			}
			cf.kind, cf.elem, cf.typ, cf.foreign = "list", kind, typ, foreign
		} else if strings.HasPrefix(f.Type, "map<") || strings.HasPrefix(f.Type, "set<") || strings.HasPrefix(f.Type, "list<") {
			return nil, fmt.Errorf("line %d: %s: this encoding carries no %s; use a list of structs", f.Line, f.Name, f.Type)
		} else {
			kind, typ, foreign, err := compactKind(s, f.Type)
			if err != nil {
				return nil, fmt.Errorf("line %d: %s: %w", f.Line, f.Name, err)
			}
			cf.kind, cf.typ, cf.foreign = kind, typ, foreign
		}
		if cf.typ != "" {
			name := cf.typ
			if cf.foreign != "" {
				name = cf.foreign + "." + cf.typ
			}
			if en := s.Enum(name); en != nil {
				cf.refuseUnknown = en.Ann["unknown"] == "refuse"
			}
		}
		var err error
		if alias := f.TypeAliases["[]"]; alias != "" {
			if td, ok := s.scalarAlias(alias); ok {
				if cf.elemMin, cf.elemMax, err = parseBounds(td.Ann["length"], 32, true); err != nil {
					return nil, fmt.Errorf("line %d: %s: typedef %s length %w", f.Line, f.Name, alias, err)
				}
			}
		}
		lengthSpec, hasLength := f.Ann["length"]
		if alias := f.TypeAliases[""]; alias != "" && !hasLength {
			if td, ok := s.scalarAlias(alias); ok {
				lengthSpec, hasLength = td.Ann["length"], true
			}
		}
		if spec, ok := lengthSpec, hasLength; ok {
			if cf.kind != "string" && cf.kind != "binary" && cf.kind != "list" {
				return nil, fmt.Errorf("line %d: %s: length bounds a string, binary or list", f.Line, f.Name)
			}
			if cf.min, cf.max, err = parseBounds(spec, 32, true); err != nil {
				return nil, fmt.Errorf("line %d: %s: length %w", f.Line, f.Name, err)
			}
		}
		if spec, ok := f.Ann["range"]; ok {
			bits := 64
			switch cf.kind {
			case "i32":
				bits = 32
			case "i64":
			default:
				return nil, fmt.Errorf("line %d: %s: range bounds an i32 or i64", f.Line, f.Name)
			}
			if cf.min, cf.max, err = parseBounds(spec, bits, false); err != nil {
				return nil, fmt.Errorf("line %d: %s: range %w", f.Line, f.Name, err)
			}
		}
		out = append(out, cf)
	}
	return out, nil
}

// validateCompact holds a thrift_compact definition to the records, enums,
// constants and engine services the compact emitters carry.
func (p *parser) validateCompact() error {
	d := p.def
	switch {
	case d.Vocab != nil || d.Proto != nil || d.Abi != nil:
		return fmt.Errorf("a thrift_compact definition declares records, enums, constants and engine services only (DEF-E10)")
	case len(d.Refusals) > 0:
		return fmt.Errorf("a thrift_compact definition declares no refusal block; its readers refuse with the encoding's own words (DEF-E10)")
	}
	for _, td := range d.Typedefs {
		if td.Base != "string" || len(td.Ann) != 1 || td.Ann["length"] == "" {
			return fmt.Errorf("typedef %s: a compact typedef names a string with its length and nothing else (DEF-E10)", td.Alias)
		}
	}
	for _, en := range d.Enums {
		for _, m := range en.Members {
			if m.ID < 1 {
				return fmt.Errorf("enum %s member %s: a compact enum value is positive", en.Name, m.Name)
			}
			if len(m.Ann) > 0 {
				return fmt.Errorf("enum %s member %s: a compact enum member is its name and value; it carries no wire spelling", en.Name, m.Name)
			}
		}
	}
	for _, st := range d.Structs {
		for k := range st.Ann {
			if k != "unknown_fields" && k != "doc" {
				return fmt.Errorf("struct %s carries %q; a compact struct takes unknown_fields and doc", st.Name, k)
			}
		}
		if st.UnknownFields != "grant" && st.UnknownFields != "refuse" {
			return fmt.Errorf("struct %s: a compact reader skips (grant) or refuses (refuse) an unknown field", st.Name)
		}
		last := 0
		for _, f := range st.Fields {
			if f.ID <= last {
				return fmt.Errorf("line %d: %s.%s: compact fields are declared in ascending id order, the order every writer emits them", f.Line, st.Name, f.Name)
			}
			if f.ID > 32767 {
				return fmt.Errorf("line %d: %s.%s: a Thrift field id is at most 32767", f.Line, st.Name, f.Name)
			}
			last = f.ID
			for k := range f.Ann {
				if k != "omit" && k != "length" && k != "range" {
					return fmt.Errorf("line %d: %s.%s carries %q; a compact field takes omit, length and range", f.Line, st.Name, f.Name, k)
				}
			}
		}
		fields, err := compactFields(d, st)
		if err != nil {
			return fmt.Errorf("struct %s: %w", st.Name, err)
		}
		for _, f := range fields {
			switch {
			case f.kind == "list" && f.Omit == "absent":
				return fmt.Errorf("line %d: %s is a list omitted when absent; an absent list and an empty one are one thing on the wire, so a list says omit = \"zero\"", f.Line, f.Name)
			case f.kind == "struct" && f.Omit == "zero":
				return fmt.Errorf("line %d: %s is a struct, and a struct has no zero to omit on", f.Line, f.Name)
			case f.kind == "binary" && f.Omit == "absent":
				return fmt.Errorf("line %d: %s is binary omitted when absent; a binary says omit = \"zero\"", f.Line, f.Name)
			}
		}
	}
	return validateCompactServices(d)
}

// compactStructs is every struct of s with its fields classified; the
// validator has already accepted each.
func compactStructs(s *Definition) []compactStruct {
	out := make([]compactStruct, 0, len(s.Structs))
	for _, st := range s.Structs {
		fields, err := compactFields(s, st)
		if err != nil {
			panic(err)
		}
		out = append(out, compactStruct{st, fields})
	}
	return out
}

type compactStruct struct {
	Struct
	fields []compactField
}

// compactLanguages are the backends a thrift_compact definition generates.
var compactLanguages = map[string]func(*Definition) (string, error){
	"go":   genCompactGo,
	"cpp":  genCompactCpp,
	"docs": func(s *Definition) (string, error) { return genDocs(s), nil },
}

// compactPaths is the backend file a compact definition writes, before its
// namespace places it.
var compactPaths = map[string]string{"go": "go/rec/rec.go", "cpp": "cpp/rec.h", "docs": "schema.html"}

// runCompact generates a thrift_compact definition: Go and C++ records and
// handlers, and the schema page.
func runCompact(path string, def *Definition, args []string, stdout io.Writer) error {
	out := args[0]
	var want []string
	for _, a := range args[1:] {
		switch {
		case strings.HasPrefix(a, "--go-import="):
			pair := strings.SplitN(strings.TrimPrefix(a, "--go-import="), "=", 2)
			if len(pair) != 2 || pair[0] == "" || pair[1] == "" || strings.ContainsAny(pair[1], "\"\\ \n\r") {
				return fmt.Errorf("--go-import requires alias=package-path")
			}
			if def.GoImports == nil {
				def.GoImports = map[string]string{}
			}
			if def.GoImports[pair[0]] != "" {
				return fmt.Errorf("duplicate Go import mapping %s", pair[0])
			}
			def.GoImports[pair[0]] = pair[1]
		case a == "--no-ipc":
			// The engine SDK serves a compact definition's services ([DEF-E11]);
			// the flag states that OA's IPC dispatcher and clients never do.
		case strings.HasPrefix(a, "-"):
			return fmt.Errorf("%s: a thrift_compact definition takes --go-import, --no-ipc and languages, not %s", path, a)
		default:
			if compactLanguages[a] == nil {
				return fmt.Errorf("%s: a thrift_compact definition generates go, cpp and docs, not %s (DEF-E10)", path, a)
			}
			if contains(want, a) {
				return fmt.Errorf("backend %s was requested twice", a)
			}
			want = append(want, a)
		}
	}
	if len(want) == 0 {
		want = []string{"go", "cpp", "docs"}
	}
	type artifact struct{ lang, path, body string }
	var artifacts []artifact
	for _, lang := range want {
		file, _ := namespacedOutput(backend{lang: lang, path: compactPaths[lang]}, def.Namespaces, "")
		if out == "--paths" {
			fmt.Fprintln(stdout, file)
			continue
		}
		body, err := compactLanguages[lang](def)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		_, body = namespacedOutput(backend{lang: lang, path: compactPaths[lang]}, def.Namespaces, body)
		artifacts = append(artifacts, artifact{lang, file, banner(lang, path, body)})
	}
	for _, a := range artifacts {
		p := filepath.Join(out, a.path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(a.body), 0o644); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%-12s %-16s %5d lines  thrift_compact\n", a.lang, a.path, strings.Count(a.body, "\n"))
	}
	return nil
}

// compactSize is a compact record's largest encoding ([DEF-A12]): a field
// header of at most four bytes, varints of at most five and ten, a length
// varint before every string, binary and list, and the stop byte.
func compactSize(s *Definition, st compactStruct, path string, depth int) encodedSize {
	if depth > compactDepthLimit {
		return encodedSize{open: path}
	}
	total := fixedSize(1)
	for _, f := range st.fields {
		where := path + "." + f.Name
		value := compactValueSize(s, f, f.kind, where, depth)
		if f.kind == "list" {
			if f.max == "" {
				value = encodedSize{open: where}
			} else {
				n, _ := strconv.ParseInt(f.max, 10, 64)
				value = fixedSize(6).plus(compactValueSize(s, f, f.elem, where+"[]", depth).times(n))
			}
		}
		total = total.plus(fixedSize(4)).plus(value)
	}
	return total
}

func compactValueSize(s *Definition, f compactField, kind, path string, depth int) encodedSize {
	switch kind {
	case "bool":
		return fixedSize(0)
	case "i32", "enum":
		return fixedSize(5)
	case "i64":
		return fixedSize(10)
	case "string", "binary":
		max := f.max
		if strings.HasSuffix(path, "[]") {
			max = f.elemMax
		}
		if max == "" {
			return encodedSize{open: path}
		}
		n, _ := strconv.ParseInt(max, 10, 64)
		return fixedSize(5 + n)
	case "list":
		return fixedSize(0)
	}
	owner := s
	if f.foreign != "" {
		for _, imp := range s.Imports {
			if imp.Alias == f.foreign {
				owner = imp.Def
			}
		}
	}
	for _, st := range compactStructs(owner) {
		if st.Name == f.typ {
			return compactSize(owner, st, path, depth+1)
		}
	}
	return encodedSize{open: path}
}

package main

import (
	"fmt"
	"strconv"
	"strings"
)

// The abi block (idl/LANGUAGE.md DEF-C1; architect rulings 2026-11-24
// appmodel-abi): the C functions and layouts of a library that runs inside
// the application (an E3 row). The generator writes each language's binding
// from it (--abi-only) and checks the library's headers against it
// (abi_header_test.go). It emits no record codec and no IPC.

// Abi is one parsed abi block.
type Abi struct {
	Name     string
	Prefix   string
	Version  int
	Enums    []AbiEnum
	Handles  []AbiHandle
	Typedefs []AbiTypedef
	Structs  []AbiStruct
	Funcs    []AbiFunc
	Doc      string
}

// AbiEnum is a C enum: each member's id is its C value.
type AbiEnum struct {
	Name, CName string
	Members     []AbiMember
}

// AbiMember is one C enum constant. Record names the generated record an
// event of this kind carries in its body, or json.
type AbiMember struct {
	Value  int
	Name   string
	Record string
}

// AbiHandle is an opaque pointer the library allocates.
type AbiHandle struct{ Name, CName string }

// AbiTypedef aliases one C scalar.
type AbiTypedef struct{ Name, CName, Base string }

// AbiStruct is a C layout in declaration order.
type AbiStruct struct {
	Name, CName string
	Fields      []AbiParam
}

// AbiParam is a function parameter or a layout field.
type AbiParam struct {
	ID     int
	Mode   string // "", "out" or "ref"
	Type   string
	Name   string
	Record string
	Doc    string
}

// AbiFunc is one exported C function, spelled <prefix><Name>.
type AbiFunc struct {
	Result string
	Name   string
	Params []AbiParam
	Doc    string
}

// abiScalars are the C scalar types legal inside an abi block.
var abiScalars = map[string]bool{"uint32_t": true, "uint64_t": true, "size_t": true, "int": true}

// abiBuiltins are the library's own span, buffer and refusal.
var abiBuiltins = map[string]bool{"bytes": true, "buffer": true, "error": true}

// abiRefused are the constructs and types refused by name inside abi.
var abiRefused = map[string]string{
	"service":    "a service is IPC under a wire_name, and a C ABI has neither",
	"const":      "a C ABI declares no constants of its own",
	"list":       "a C ABI passes a list as a span carrying a record",
	"map":        "a C ABI passes a map as a span carrying a record",
	"optional":   "a C layout has no optional field",
	"required":   "a C layout has no required field",
	"binary":     "the library's span is bytes",
	"i32":        "C spells its widths uint32_t, uint64_t, size_t and int",
	"i64":        "C spells its widths uint32_t, uint64_t, size_t and int",
	"bool":       "C spells its widths uint32_t, uint64_t, size_t and int",
	"string":     "the library's span is bytes",
	"json":       "the library's span is bytes; record = \"json\" names what it carries",
	"abi":        "an abi block holds no other",
	"protocol":   "an abi block holds no protocol",
	"refusal":    "an abi block holds no refusal",
	"vocabulary": "an abi block holds no vocabulary",
	"include":    "an abi block holds no include",
	"namespace":  "an abi block holds no namespace",
	"encoding":   "an abi block holds no encoding",
}

func abiSnake(name string) string {
	var b strings.Builder
	for i, r := range name {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				b.WriteByte('_')
			}
			r += 'a' - 'A'
		}
		b.WriteRune(r)
	}
	return b.String()
}

// CType is the C spelling of a declared or built-in abi type.
func (a *Abi) CType(name string) string {
	if abiScalars[name] {
		return name
	}
	for _, e := range a.Enums {
		if e.Name == name {
			return e.CName
		}
	}
	for _, h := range a.Handles {
		if h.Name == name {
			return h.CName
		}
	}
	for _, t := range a.Typedefs {
		if t.Name == name {
			return t.CName
		}
	}
	for _, s := range a.Structs {
		if s.Name == name {
			return s.CName
		}
	}
	return a.Prefix + name
}

// Kind reports what an abi type name is: scalar, builtin, enum, handle,
// typedef, struct, or "" when it names nothing.
func (a *Abi) Kind(name string) string {
	switch {
	case abiScalars[name]:
		return "scalar"
	case abiBuiltins[name]:
		return "builtin"
	}
	for _, e := range a.Enums {
		if e.Name == name {
			return "enum"
		}
	}
	for _, h := range a.Handles {
		if h.Name == name {
			return "handle"
		}
	}
	for _, t := range a.Typedefs {
		if t.Name == name {
			return "typedef"
		}
	}
	for _, s := range a.Structs {
		if s.Name == name {
			return "struct"
		}
	}
	return ""
}

// Struct returns the named layout.
func (a *Abi) Struct(name string) *AbiStruct {
	for i := range a.Structs {
		if a.Structs[i].Name == name {
			return &a.Structs[i]
		}
	}
	return nil
}

// Func returns the named function.
func (a *Abi) Func(name string) *AbiFunc {
	for i := range a.Funcs {
		if a.Funcs[i].Name == name {
			return &a.Funcs[i]
		}
	}
	return nil
}

// CParam is the C spelling of one parameter's type, pointers and const
// included, without its name: "oa_appmodel_bytes", "const oa_appmodel_event*".
func (a *Abi) CParam(p AbiParam) string {
	base := a.CType(p.Type)
	kind := a.Kind(p.Type)
	if kind == "handle" {
		base += "*"
	}
	if p.Type == "buffer" {
		return base + "*"
	}
	switch p.Mode {
	case "out":
		return base + "*"
	case "ref":
		return "const " + base + "*"
	}
	return base
}

func (p *parser) abiDef() error {
	line := p.peek().line
	p.i++
	if p.def.Abi != nil {
		return fmt.Errorf("line %d: abi %s is the second in this definition; a definition describes one library", line, p.peek().text)
	}
	name, err := p.ident()
	if err != nil {
		return err
	}
	if err := p.want("{"); err != nil {
		return err
	}
	a := &Abi{Name: name}
	names := map[string]bool{}
	declare := func(line int, n string) error {
		if names[n] || abiScalars[n] || abiBuiltins[n] {
			return fmt.Errorf("line %d: abi %s declares %s twice", line, name, n)
		}
		names[n] = true
		return nil
	}
	for !p.at("}") {
		t := p.peek()
		if t.kind == "eof" {
			return fmt.Errorf("line %d: abi %s is not closed", line, name)
		}
		if why, bad := abiRefused[t.text]; bad {
			return fmt.Errorf("line %d: %s is not legal inside abi — %s", t.line, t.text, why)
		}
		if why, bad := forbidden[t.text]; bad {
			return fmt.Errorf("line %d: %s is not in this profile — %s", t.line, t.text, why)
		}
		switch t.text {
		case "enum":
			p.i++
			en, err := p.abiEnum()
			if err != nil {
				return err
			}
			if err := declare(t.line, en.Name); err != nil {
				return err
			}
			a.Enums = append(a.Enums, en)
		case "handle":
			p.i++
			n, err := p.ident()
			if err != nil {
				return err
			}
			ann, err := p.annotations(false)
			if err != nil {
				return err
			}
			cname, err := abiCName(ann, t.line, n)
			if err != nil {
				return err
			}
			if err := declare(t.line, n); err != nil {
				return err
			}
			a.Handles = append(a.Handles, AbiHandle{Name: n, CName: cname})
			p.skipSeparator()
		case "typedef":
			p.i++
			base, err := p.ident()
			if err != nil {
				return err
			}
			if !abiScalars[base] {
				return fmt.Errorf("line %d: an abi typedef aliases uint32_t, uint64_t, size_t or int, not %s", t.line, base)
			}
			n, err := p.ident()
			if err != nil {
				return err
			}
			ann, err := p.annotations(false)
			if err != nil {
				return err
			}
			cname, err := abiCName(ann, t.line, n)
			if err != nil {
				return err
			}
			if err := declare(t.line, n); err != nil {
				return err
			}
			a.Typedefs = append(a.Typedefs, AbiTypedef{Name: n, CName: cname, Base: base})
			p.skipSeparator()
		case "struct":
			p.i++
			n, err := p.ident()
			if err != nil {
				return err
			}
			if err := p.want("{"); err != nil {
				return err
			}
			st := AbiStruct{Name: n}
			for !p.at("}") {
				f, err := p.abiParam(false)
				if err != nil {
					return err
				}
				if f.ID != len(st.Fields)+1 {
					return fmt.Errorf("line %d: abi struct %s numbers its fields from 1 without a gap", t.line, n)
				}
				st.Fields = append(st.Fields, f)
			}
			p.i++
			ann, err := p.annotations(false)
			if err != nil {
				return err
			}
			if st.CName, err = abiCName(ann, t.line, n); err != nil {
				return err
			}
			if err := declare(t.line, n); err != nil {
				return err
			}
			a.Structs = append(a.Structs, st)
			p.skipSeparator()
		default:
			fn, err := p.abiFunc()
			if err != nil {
				return err
			}
			if names["func:"+fn.Name] {
				return fmt.Errorf("line %d: abi %s declares function %s twice", t.line, name, fn.Name)
			}
			names["func:"+fn.Name] = true
			a.Funcs = append(a.Funcs, fn)
		}
	}
	p.i++
	ann, err := p.annotations(false)
	if err != nil {
		return err
	}
	for k := range ann {
		if k != "prefix" && k != "version" && k != "doc" {
			return fmt.Errorf("abi %s carries %q, and an abi takes prefix, version and doc", name, k)
		}
	}
	a.Prefix, a.Doc = ann["prefix"], ann["doc"]
	if a.Prefix == "" || strings.Trim(a.Prefix, "abcdefghijklmnopqrstuvwxyz0123456789_") != "" || !strings.HasSuffix(a.Prefix, "_") {
		return fmt.Errorf("abi %s needs prefix, the C symbol prefix in lowercase ending in _", name)
	}
	if a.Version, err = strconv.Atoi(ann["version"]); err != nil || a.Version < 1 {
		return fmt.Errorf("abi %s needs version, the positive value %sabi_version returns", name, a.Prefix)
	}
	for i := range a.Enums {
		if a.Enums[i].CName == "" {
			a.Enums[i].CName = a.Prefix + abiSnake(a.Enums[i].Name)
		}
	}
	for i := range a.Handles {
		if a.Handles[i].CName == "" {
			a.Handles[i].CName = a.Prefix + abiSnake(a.Handles[i].Name)
		}
	}
	for i := range a.Typedefs {
		if a.Typedefs[i].CName == "" {
			a.Typedefs[i].CName = a.Prefix + abiSnake(a.Typedefs[i].Name)
		}
	}
	for i := range a.Structs {
		if a.Structs[i].CName == "" {
			a.Structs[i].CName = a.Prefix + abiSnake(a.Structs[i].Name)
		}
	}
	p.def.Abi = a
	return nil
}

func (p *parser) skipSeparator() {
	if p.at(",") || p.at(";") {
		p.i++
	}
}

func abiCName(ann map[string]string, line int, name string) (string, error) {
	for k := range ann {
		if k != "c.name" && k != "doc" {
			return "", fmt.Errorf("line %d: %s carries %q, and an abi declaration takes c.name and doc", line, name, k)
		}
	}
	return ann["c.name"], nil
}

func (p *parser) abiEnum() (AbiEnum, error) {
	name, err := p.ident()
	if err != nil {
		return AbiEnum{}, err
	}
	if err := p.want("{"); err != nil {
		return AbiEnum{}, err
	}
	en := AbiEnum{Name: name}
	values, words := map[int]bool{}, map[string]bool{}
	for !p.at("}") {
		line := p.peek().line
		idTok := p.next()
		if idTok.kind != "int" {
			return AbiEnum{}, fmt.Errorf("line %d: every abi enum member carries its C value, and %q is not one", line, idTok.text)
		}
		value, _ := strconv.Atoi(idTok.text)
		if err := p.want(":"); err != nil {
			return AbiEnum{}, err
		}
		member, err := p.ident()
		if err != nil {
			return AbiEnum{}, err
		}
		ann, err := p.annotations(false)
		if err != nil {
			return AbiEnum{}, err
		}
		for k := range ann {
			if k != "record" && k != "doc" {
				return AbiEnum{}, fmt.Errorf("line %d: %s.%s carries %q, and an abi enum member takes record and doc", line, name, member, k)
			}
		}
		if values[value] || words[member] {
			return AbiEnum{}, fmt.Errorf("line %d: abi enum %s repeats %s or its value %d", line, name, member, value)
		}
		values[value], words[member] = true, true
		en.Members = append(en.Members, AbiMember{Value: value, Name: member, Record: ann["record"]})
		p.skipSeparator()
	}
	p.i++
	ann, err := p.annotations(false)
	if err != nil {
		return AbiEnum{}, err
	}
	en.CName, err = abiCName(ann, p.peek().line, name)
	p.skipSeparator()
	return en, err
}

// abiParam reads "<id>: [out|ref] <type> <name> [(record = ..., doc = ...)]".
// A layout field takes no modifier.
func (p *parser) abiParam(parameter bool) (AbiParam, error) {
	line := p.peek().line
	idTok := p.next()
	if idTok.kind != "int" {
		return AbiParam{}, fmt.Errorf("line %d: every abi parameter and field carries an id, and %q is not one", line, idTok.text)
	}
	id, _ := strconv.Atoi(idTok.text)
	if err := p.want(":"); err != nil {
		return AbiParam{}, err
	}
	param := AbiParam{ID: id}
	t := p.peek()
	if why, bad := abiRefused[t.text]; bad {
		return AbiParam{}, fmt.Errorf("line %d: %s is not legal inside abi — %s", t.line, t.text, why)
	}
	if t.text == "out" || t.text == "ref" {
		if !parameter {
			return AbiParam{}, fmt.Errorf("line %d: an abi struct field is a value; %s belongs to a parameter", t.line, t.text)
		}
		param.Mode = t.text
		p.i++
	}
	typ, err := p.abiType()
	if err != nil {
		return AbiParam{}, err
	}
	param.Type = typ
	if param.Name, err = p.ident(); err != nil {
		return AbiParam{}, err
	}
	ann, err := p.annotations(false)
	if err != nil {
		return AbiParam{}, err
	}
	for k := range ann {
		if k != "record" && k != "doc" {
			return AbiParam{}, fmt.Errorf("line %d: %s carries %q, and an abi parameter or field takes record and doc", line, param.Name, k)
		}
	}
	param.Record, param.Doc = ann["record"], ann["doc"]
	if param.Record != "" && typ != "bytes" && typ != "buffer" {
		return AbiParam{}, fmt.Errorf("line %d: %s carries record, which names what a span or buffer carries", line, param.Name)
	}
	p.skipSeparator()
	return param, nil
}

func (p *parser) abiType() (string, error) {
	t := p.next()
	if t.kind != "ident" {
		return "", fmt.Errorf("line %d: expected an abi type, found %q", t.line, t.text)
	}
	if why, bad := abiRefused[t.text]; bad {
		return "", fmt.Errorf("line %d: %s is not legal inside abi — %s", t.line, t.text, why)
	}
	return t.text, nil
}

func (p *parser) abiFunc() (AbiFunc, error) {
	line := p.peek().line
	result, err := p.abiType()
	if err != nil {
		return AbiFunc{}, err
	}
	name, err := p.ident()
	if err != nil {
		return AbiFunc{}, err
	}
	if err := p.want("("); err != nil {
		return AbiFunc{}, fmt.Errorf("line %d: %s %s: %w", line, result, name, err)
	}
	fn := AbiFunc{Result: result, Name: name}
	for !p.at(")") {
		param, err := p.abiParam(true)
		if err != nil {
			return AbiFunc{}, err
		}
		if param.ID != len(fn.Params)+1 {
			return AbiFunc{}, fmt.Errorf("line %d: %s numbers its parameters from 1 without a gap", line, name)
		}
		fn.Params = append(fn.Params, param)
	}
	p.i++
	ann, err := p.annotations(false)
	if err != nil {
		return AbiFunc{}, err
	}
	for k := range ann {
		if k != "doc" {
			return AbiFunc{}, fmt.Errorf("line %d: %s carries %q, and an abi function takes doc", line, name, k)
		}
	}
	fn.Doc = ann["doc"]
	p.skipSeparator()
	return fn, nil
}

// validateAbi checks that every type an abi block names is declared and that
// every record it names is a record of this definition.
func (p *parser) validateAbi() error {
	a := p.def.Abi
	if a == nil {
		return nil
	}
	record := func(where, r string) error {
		if r == "" || r == "json" || r == "list<string>" {
			return nil
		}
		if inner := listElement(r); inner != "" {
			r = inner
		}
		if !p.def.IsStruct(r) && p.def.Enum(r) == nil {
			return fmt.Errorf("abi %s: %s names record %s, which this definition does not declare", a.Name, where, r)
		}
		return nil
	}
	typed := func(where, typ string, param bool) error {
		kind := a.Kind(typ)
		switch {
		case kind == "":
			return fmt.Errorf("abi %s: %s has type %s, which the block does not declare", a.Name, where, typ)
		case !param && (typ == "buffer" || typ == "error" || kind == "handle"):
			return fmt.Errorf("abi %s: %s is a layout field of type %s, which only a parameter takes", a.Name, where, typ)
		}
		return nil
	}
	for _, en := range a.Enums {
		for _, m := range en.Members {
			if err := record(en.Name+"."+m.Name, m.Record); err != nil {
				return err
			}
		}
	}
	for _, st := range a.Structs {
		for _, f := range st.Fields {
			where := st.Name + "." + f.Name
			if err := typed(where, f.Type, false); err != nil {
				return err
			}
			if err := record(where, f.Record); err != nil {
				return err
			}
		}
	}
	for _, fn := range a.Funcs {
		if k := a.Kind(fn.Result); k != "enum" && k != "scalar" && k != "typedef" {
			return fmt.Errorf("abi %s: %s returns %s; a function returns an enum or a scalar", a.Name, fn.Name, fn.Result)
		}
		for _, param := range fn.Params {
			where := fn.Name + "." + param.Name
			if err := typed(where, param.Type, true); err != nil {
				return err
			}
			if err := record(where, param.Record); err != nil {
				return err
			}
			if param.Type == "buffer" && param.Mode != "" {
				return fmt.Errorf("abi %s: %s is a buffer, which is always the caller's storage; it takes no modifier", a.Name, where)
			}
			if param.Type == "error" && param.Mode != "out" {
				return fmt.Errorf("abi %s: %s is an error, which the library writes; it is out", a.Name, where)
			}
		}
	}
	if a.Func("abi_version") == nil {
		return fmt.Errorf("abi %s declares no abi_version, the function its version names", a.Name)
	}
	return nil
}

// abiBuiltinLayouts are the C layouts of bytes, buffer and error, spelled
// <prefix>bytes, <prefix>buffer and <prefix>error.
var abiBuiltinLayouts = map[string][][2]string{
	"bytes":  {{"const char*", "data"}, {"size_t", "size"}},
	"buffer": {{"char*", "data"}, {"size_t", "capacity"}, {"size_t", "size"}},
	"error":  {{"const char*", "word"}, {"size_t", "offset"}},
}

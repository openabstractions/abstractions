package main

import (
	"fmt"
	"go/format"
	"sort"
	"strconv"
	"strings"
)

// genCompactGo emits a thrift_compact definition's Go codec: one type per
// enum and struct, and AppendCompact and UnmarshalCompact per struct. A
// definition that includes no other compact definition also carries the
// IPC-F1 frame helpers, which frame the includers' records too. Binary fields alias the decoded frame; nothing is
// copied that the caller can keep in place.
func genCompactGo(s *Definition) (string, error) {
	var b strings.Builder
	b.WriteString("package rec\n\n")
	aliases := compactForeignAliases(s)
	imports := []string{"strconv"}
	if len(aliases) == 0 {
		imports = append(imports, "encoding/binary", "io")
	} else if len(s.Services) > 0 {
		imports = append(imports, "io")
	}
	if len(s.Services) > 0 {
		imports = append(imports, "context")
	}
	sort.Strings(imports)
	b.WriteString("import (\n")
	for _, imp := range imports {
		fmt.Fprintf(&b, "\t%q\n", imp)
	}
	for _, alias := range aliases {
		path := s.GoImports[alias]
		if path == "" {
			return "", fmt.Errorf("include %s needs --go-import=%s=<package path>", alias, alias)
		}
		fmt.Fprintf(&b, "\n\t%s %q\n", goCompactAlias(alias), path)
	}
	b.WriteString(")\n\n")
	b.WriteString(compactGoRuntime)
	if len(aliases) == 0 {
		b.WriteString(compactGoFrame)
	}
	for _, c := range s.Consts {
		emitCompactGoConst(&b, c)
	}
	for _, en := range s.Enums {
		emitCompactGoEnum(&b, en)
	}
	for _, st := range compactStructs(s) {
		emitCompactGoStruct(&b, st)
	}
	if compactUses(s, "loan") {
		b.WriteString(compactGoModel)
	}
	if compactUses(s, "reserve") {
		b.WriteString(compactGoReserver)
	}
	emitCompactGoServices(&b, s)
	if len(s.Services) > 0 {
		emitCompactGoClients(&b, s)
	}
	formatted, err := format.Source([]byte(b.String()))
	if err != nil {
		return "", fmt.Errorf("generated Go does not parse: %w", err)
	}
	return string(formatted), nil
}

func compactForeignAliases(s *Definition) []string {
	seen := map[string]bool{}
	for _, st := range compactStructs(s) {
		for _, f := range st.fields {
			if f.foreign != "" {
				seen[f.foreign] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for a := range seen {
		out = append(out, a)
	}
	sort.Strings(out)
	return out
}

func goCompactAlias(alias string) string { return "oa_dependency_" + alias }

func emitCompactGoConst(b *strings.Builder, c Const) {
	name := goName(c.Name)
	switch {
	case c.Type == "i32" || c.Type == "i64":
		fmt.Fprintf(b, "const %s %s = %d\n\n", name, map[string]string{"i32": "int32", "i64": "int64"}[c.Type], c.Ints[0])
	case c.Type == "string":
		fmt.Fprintf(b, "const %s = %s\n\n", name, constantString(c.Strings[0], "go"))
	case c.Type == "list<string>":
		quoted := make([]string, len(c.Strings))
		for i, v := range c.Strings {
			quoted[i] = constantString(v, "go")
		}
		fmt.Fprintf(b, "var %s = []string{%s}\n\n", name, strings.Join(quoted, ", "))
	default:
		parts := make([]string, len(c.Ints))
		for i, v := range c.Ints {
			parts[i] = strconv.FormatInt(v, 10)
		}
		fmt.Fprintf(b, "var %s = []int32{%s}\n\n", name, strings.Join(parts, ", "))
	}
}

func emitCompactGoEnum(b *strings.Builder, en Enum) {
	name := goName(en.Name)
	if doc := en.Ann["doc"]; doc != "" {
		b.WriteString(structDoc(Struct{Ann: map[string]string{"doc": doc}}, "// "))
	}
	fmt.Fprintf(b, "type %s int32\n\nconst (\n", name)
	for _, m := range en.Members {
		fmt.Fprintf(b, "\t%s%s %s = %d\n", name, goName(m.Name), name, m.ID)
	}
	b.WriteString(")\n\n")
	fmt.Fprintf(b, "// String returns v's member name, or its number when v names no member.\nfunc (v %s) String() string {\n\tswitch v {\n", name)
	for _, m := range en.Members {
		fmt.Fprintf(b, "\tcase %s%s:\n\t\treturn %q\n", name, goName(m.Name), m.Name)
	}
	b.WriteString("\t}\n\treturn strconv.Itoa(int(v))\n}\n\n")
	fmt.Fprintf(b, "// Known reports whether v names a member.\nfunc (v %s) Known() bool {\n\tswitch v {\n\tcase ", name)
	members := make([]string, len(en.Members))
	for i, m := range en.Members {
		members[i] = name + goName(m.Name)
	}
	b.WriteString(strings.Join(members, ", "))
	b.WriteString(":\n\t\treturn true\n\t}\n\treturn false\n}\n\n")
}

// goCompactType is the Go type of one value of kind/typ.
func goCompactType(kind, typ, foreign string) string {
	switch kind {
	case "bool":
		return "bool"
	case "i32":
		return "int32"
	case "i64":
		return "int64"
	case "string":
		return "string"
	case "binary":
		return "[]byte"
	}
	if foreign != "" {
		return goCompactAlias(foreign) + "." + goName(typ)
	}
	return goName(typ)
}

func goCompactFieldType(f compactField) string {
	if f.kind == "list" {
		return "[]" + goCompactType(f.elem, f.typ, f.foreign)
	}
	t := goCompactType(f.kind, f.typ, f.foreign)
	if f.optionalPointer() {
		return "*" + t
	}
	return t
}

func emitCompactGoStruct(b *strings.Builder, st compactStruct) {
	name := goName(st.Name)
	b.WriteString(structDoc(st.Struct, "// "))
	fmt.Fprintf(b, "type %s struct {\n", name)
	for _, f := range st.fields {
		fmt.Fprintf(b, "\t%s %s\n", f.Ident("go"), goCompactFieldType(f))
	}
	b.WriteString("}\n\n")

	// Encoder.
	fmt.Fprintf(b, "// AppendCompact appends v in Apache Thrift's compact protocol.\nfunc (v *%s) AppendCompact(out []byte) []byte {\n", name)
	if len(st.fields) > 0 {
		b.WriteString("\tlast := 0\n")
	}
	for _, f := range st.fields {
		emitCompactGoEncodeField(b, f)
	}
	b.WriteString("\treturn append(out, 0)\n}\n\n")

	// Decoder.
	fmt.Fprintf(b, "// UnmarshalCompact reads one %s that fills data exactly. Binary fields alias data.\nfunc (v *%s) UnmarshalCompact(data []byte) error {\n\tr := compactReader{data: data}\n\tif err := v.decodeCompact(&r, 1); err != nil {\n\t\treturn err\n\t}\n\tif r.pos != len(data) {\n\t\treturn r.fail(\"trailing_bytes\")\n\t}\n\treturn nil\n}\n\n", name, name)
	fmt.Fprintf(b, "// DecodeCompactPrefix reads one %s from the front of data at nesting depth\n// and returns the bytes it read. A record that includes this definition calls it.\nfunc (v *%s) DecodeCompactPrefix(data []byte, depth int) (int, error) {\n\tr := compactReader{data: data}\n\terr := v.decodeCompact(&r, depth)\n\treturn r.pos, err\n}\n\n", name, name)
	fmt.Fprintf(b, "func (v *%s) decodeCompact(r *compactReader, depth int) error {\n\tif depth > compactDepthLimit {\n\t\treturn r.fail(\"depth_exceeded\")\n\t}\n\t*v = %s{}\n", name, name)
	if len(st.fields) > 0 {
		fmt.Fprintf(b, "\tvar seen [%d]bool\n", len(st.fields))
	}
	at, typ := "at", "typ"
	if len(st.fields) == 0 && !st.RefuseUnknown() {
		at = "_"
	}
	if len(st.fields) == 0 && st.RefuseUnknown() {
		typ = "_"
	}
	b.WriteString("\tlast := 0\n\tfor {\n")
	if at != "_" {
		b.WriteString("\t\tat := r.pos\n")
	}
	fmt.Fprintf(b, "\t\tid, %s, stop, err := r.fieldHeader(&last)\n\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n\t\tif stop {\n\t\t\tbreak\n\t\t}\n\t\tswitch id {\n", typ)
	for i, f := range st.fields {
		fmt.Fprintf(b, "\t\tcase %d:\n\t\t\tif seen[%d] {\n\t\t\t\treturn r.failAt(at, \"duplicate_field\")\n\t\t\t}\n\t\t\tseen[%d] = true\n", f.ID, i, i)
		emitCompactGoDecodeField(b, f)
	}
	b.WriteString("\t\tdefault:\n")
	if st.RefuseUnknown() {
		b.WriteString("\t\t\treturn r.failAt(at, \"unknown_field\")\n")
	} else {
		b.WriteString("\t\t\tif err := r.skip(typ, depth+1); err != nil {\n\t\t\t\treturn err\n\t\t\t}\n")
	}
	b.WriteString("\t\t}\n\t}\n")
	for i, f := range st.fields {
		if f.Omit == "never" {
			fmt.Fprintf(b, "\tif !seen[%d] {\n\t\treturn r.fail(\"missing_field\")\n\t}\n", i)
		}
	}
	b.WriteString("\treturn nil\n}\n\n")
}

func emitCompactGoEncodeField(b *strings.Builder, f compactField) {
	v := "v." + f.Ident("go")
	value := v
	if f.optionalPointer() {
		value = "*" + v
	}
	cond := ""
	switch {
	case f.Omit == "absent":
		cond = v + " != nil"
	case f.Omit == "zero" && f.kind == "list", f.Omit == "zero" && (f.kind == "string" || f.kind == "binary"):
		cond = "len(" + v + ") > 0"
	case f.Omit == "zero" && f.kind == "bool":
		cond = v
	case f.Omit == "zero":
		cond = v + " != 0"
	}
	ind := "\t"
	if cond != "" {
		fmt.Fprintf(b, "\tif %s {\n", cond)
		ind = "\t\t"
	}
	if f.kind == "bool" {
		fmt.Fprintf(b, "%sout = appendBoolField(out, &last, %d, %s)\n", ind, f.ID, value)
	} else {
		fmt.Fprintf(b, "%sout = appendField(out, &last, %d, %d)\n", ind, f.ID, f.wire())
		if f.kind == "list" {
			fmt.Fprintf(b, "%sout = appendListHeader(out, len(%s), %d)\n", ind, v, compactElemWire(f.elem))
			fmt.Fprintf(b, "%sfor i := range %s {\n", ind, v)
			b.WriteString(goCompactEncodeValue(ind+"\t", f.elem, v+"[i]"))
			fmt.Fprintf(b, "%s}\n", ind)
		} else {
			b.WriteString(goCompactEncodeValue(ind, f.kind, value))
		}
	}
	if cond != "" {
		b.WriteString("\t}\n")
	}
}

func goCompactEncodeValue(ind, kind, value string) string {
	switch kind {
	case "i32":
		return ind + "out = appendZigzag(out, int64(" + value + "))\n"
	case "enum":
		return ind + "out = appendZigzag(out, int64(" + value + "))\n"
	case "i64":
		return ind + "out = appendZigzag(out, " + value + ")\n"
	case "string":
		return ind + "out = appendBytes(out, " + value + ")\n"
	case "binary":
		return ind + "out = appendBytes(out, " + value + ")\n"
	}
	// A struct nested in another is its standalone encoding: the compact
	// protocol restarts field deltas inside every struct.
	if strings.HasPrefix(value, "*") {
		value = value[1:]
	} else {
		value = "&" + value
	}
	return ind + "out = (" + value + ").AppendCompact(out)\n"
}

func emitCompactGoDecodeField(b *strings.Builder, f compactField) {
	target := "v." + f.Ident("go")
	if f.kind == "bool" {
		fmt.Fprintf(b, "\t\t\tif typ != %d && typ != %d {\n\t\t\t\treturn r.failAt(at, \"wrong_type\")\n\t\t\t}\n", ctBoolTrue, ctBoolFalse)
		if f.optionalPointer() {
			fmt.Fprintf(b, "\t\t\tflag := typ == %d\n\t\t\t%s = &flag\n", ctBoolTrue, target)
		} else {
			fmt.Fprintf(b, "\t\t\t%s = typ == %d\n", target, ctBoolTrue)
		}
		return
	}
	fmt.Fprintf(b, "\t\t\tif typ != %d {\n\t\t\t\treturn r.failAt(at, \"wrong_type\")\n\t\t\t}\n", f.wire())
	if f.kind == "list" {
		fmt.Fprintf(b, "\t\t\tn, err := r.listHeader(%d)\n\t\t\tif err != nil {\n\t\t\t\treturn err\n\t\t\t}\n", compactElemWire(f.elem))
		b.WriteString(goCompactBounds("\t\t\t", f, "n"))
		fmt.Fprintf(b, "\t\t\t%s = make([]%s, n)\n\t\t\tfor i := range %s {\n", target, goCompactType(f.elem, f.typ, f.foreign), target)
		b.WriteString(goCompactDecodeValue("\t\t\t\t", f, f.elem, target+"[i]", false))
		b.WriteString("\t\t\t}\n")
		return
	}
	b.WriteString(goCompactDecodeValue("\t\t\t", f, f.kind, target, f.optionalPointer()))
}

// goCompactBounds checks a declared length or range against value.
func goCompactBounds(ind string, f compactField, value string) string {
	var conds []string
	if f.min != "" {
		conds = append(conds, fmt.Sprintf("int64(%s) < %s", value, f.min))
	}
	if f.max != "" {
		conds = append(conds, fmt.Sprintf("int64(%s) > %s", value, f.max))
	}
	if len(conds) == 0 {
		return ""
	}
	return fmt.Sprintf("%sif %s {\n%s\treturn r.failAt(at, \"bad_value\")\n%s}\n", ind, strings.Join(conds, " || "), ind, ind)
}

func goCompactDecodeValue(ind string, f compactField, kind, target string, pointer bool) string {
	var b strings.Builder
	assign := func(expr string) {
		if pointer {
			fmt.Fprintf(&b, "%sx := %s\n%s%s = &x\n", ind, expr, ind, target)
		} else {
			fmt.Fprintf(&b, "%s%s = %s\n", ind, target, expr)
		}
	}
	scalarBounds := f.kind != "list" // a list's bounds count its elements
	switch kind {
	case "i32", "i64", "enum":
		fmt.Fprintf(&b, "%sn, err := r.zigzag(%d)\n%sif err != nil {\n%s\treturn err\n%s}\n", ind, map[string]int{"i32": 32, "enum": 32, "i64": 64}[kind], ind, ind, ind)
		if scalarBounds && kind != "enum" {
			b.WriteString(goCompactBounds(ind, f, "n"))
		}
		if kind == "enum" {
			t := goCompactType(kind, f.typ, f.foreign)
			if compactEnumRefuses(f) {
				fmt.Fprintf(&b, "%sif !%s(n).Known() {\n%s\treturn r.failAt(at, \"bad_enum\")\n%s}\n", ind, t, ind, ind)
			}
			assign(t + "(n)")
		} else {
			assign(goCompactType(kind, "", "") + "(n)")
		}
	case "string", "binary":
		fmt.Fprintf(&b, "%sraw, err := r.bytes()\n%sif err != nil {\n%s\treturn err\n%s}\n", ind, ind, ind, ind)
		if scalarBounds {
			b.WriteString(goCompactBounds(ind, f, "len(raw)"))
		} else {
			b.WriteString(goCompactBounds(ind, compactField{min: f.elemMin, max: f.elemMax}, "len(raw)"))
		}
		if kind == "string" {
			assign("string(raw)")
		} else {
			assign("raw")
		}
	default:
		t := goCompactType(kind, f.typ, f.foreign)
		if pointer {
			fmt.Fprintf(&b, "%s%s = new(%s)\n", ind, target, t)
		}
		ref := target
		if !pointer {
			ref = "&" + target
		}
		if f.foreign != "" {
			fmt.Fprintf(&b, "%sused, err := (%s).DecodeCompactPrefix(r.data[r.pos:], depth+1)\n%sr.pos += used\n%sif err != nil {\n%s\treturn err\n%s}\n", ind, ref, ind, ind, ind, ind)
		} else {
			fmt.Fprintf(&b, "%sif err := (%s).decodeCompact(r, depth+1); err != nil {\n%s\treturn err\n%s}\n", ind, ref, ind, ind)
		}
	}
	return b.String()
}

// compactEnumRefuses reports whether f's enum refuses a member it does not
// know; an enum that grants carries the number through.
func compactEnumRefuses(f compactField) bool { return f.refuseUnknown }

const compactGoRuntime = `// Refusal is a frame this codec refuses: the word and the byte offset at
// which the reader refused it.
type Refusal struct {
	Word   string
	Offset int
}

func (r *Refusal) Error() string {
	return "thrift_compact: " + r.Word + " at byte " + strconv.Itoa(r.Offset)
}

const compactDepthLimit = 64

func appendUvarint(out []byte, v uint64) []byte {
	for v >= 0x80 {
		out = append(out, byte(v)|0x80)
		v >>= 7
	}
	return append(out, byte(v))
}

func appendZigzag(out []byte, v int64) []byte {
	return appendUvarint(out, uint64(v<<1)^uint64(v>>63))
}

func appendBytes[T string | []byte](out []byte, v T) []byte {
	out = appendUvarint(out, uint64(len(v)))
	return append(out, v...)
}

func appendField(out []byte, last *int, id int, typ byte) []byte {
	if delta := id - *last; delta > 0 && delta <= 15 {
		out = append(out, byte(delta<<4)|typ)
	} else {
		out = appendZigzag(append(out, typ), int64(id))
	}
	*last = id
	return out
}

func appendBoolField(out []byte, last *int, id int, v bool) []byte {
	if v {
		return appendField(out, last, id, 1)
	}
	return appendField(out, last, id, 2)
}

func appendListHeader(out []byte, n int, elem byte) []byte {
	if n < 15 {
		return append(out, byte(n<<4)|elem)
	}
	return appendUvarint(append(out, 0xf0|elem), uint64(n))
}

type compactReader struct {
	data []byte
	pos  int
}

func (r *compactReader) fail(word string) error { return &Refusal{Word: word, Offset: r.pos} }

func (r *compactReader) failAt(at int, word string) error { return &Refusal{Word: word, Offset: at} }

func (r *compactReader) next() (byte, error) {
	if r.pos >= len(r.data) {
		return 0, r.fail("malformed")
	}
	c := r.data[r.pos]
	r.pos++
	return c, nil
}

// uvarint reads an unsigned varint of at most bits significant bits.
func (r *compactReader) uvarint(bits uint) (uint64, error) {
	at := r.pos
	var v uint64
	for shift := uint(0); shift < 70; shift += 7 {
		c, err := r.next()
		if err != nil {
			return 0, err
		}
		if shift >= bits || bits-shift < 7 && uint64(c&0x7f)>>(bits-shift) != 0 {
			return 0, r.failAt(at, "malformed")
		}
		v |= uint64(c&0x7f) << shift
		if c < 0x80 {
			return v, nil
		}
	}
	return 0, r.failAt(at, "malformed")
}

func (r *compactReader) zigzag(bits uint) (int64, error) {
	u, err := r.uvarint(bits)
	if err != nil {
		return 0, err
	}
	return int64(u>>1) ^ -int64(u&1), nil
}

func (r *compactReader) bytes() ([]byte, error) {
	at := r.pos
	n, err := r.uvarint(32)
	if err != nil {
		return nil, err
	}
	if n > uint64(len(r.data)-r.pos) || n > 0x7fffffff {
		return nil, r.failAt(at, "malformed")
	}
	out := r.data[r.pos : r.pos+int(n) : r.pos+int(n)]
	r.pos += int(n)
	return out, nil
}

func (r *compactReader) fieldHeader(last *int) (int, byte, bool, error) {
	c, err := r.next()
	if err != nil {
		return 0, 0, false, err
	}
	if c == 0 {
		return 0, 0, true, nil
	}
	typ := c & 0x0f
	id := *last + int(c>>4)
	if c>>4 == 0 {
		n, err := r.zigzag(16)
		if err != nil {
			return 0, 0, false, err
		}
		if n < -32768 || n > 32767 {
			return 0, 0, false, r.fail("malformed")
		}
		id = int(n)
	}
	*last = id
	return id, typ, false, nil
}

// listHeader reads a list header whose element type must be elem; every
// element takes at least one byte, so a count is bounded by what remains.
func (r *compactReader) listHeader(elem byte) (int, error) {
	at := r.pos
	n, typ, err := r.anyListHeader()
	if err != nil {
		return 0, err
	}
	if typ != elem && n > 0 {
		return 0, r.failAt(at, "wrong_type")
	}
	return n, nil
}

func (r *compactReader) anyListHeader() (int, byte, error) {
	at := r.pos
	c, err := r.next()
	if err != nil {
		return 0, 0, err
	}
	n := int(c >> 4)
	if n == 15 {
		u, err := r.uvarint(31)
		if err != nil {
			return 0, 0, err
		}
		n = int(u)
	}
	if n > len(r.data)-r.pos {
		return 0, 0, r.failAt(at, "malformed")
	}
	return n, c & 0x0f, nil
}

// skip passes over one value of compact type typ, as a reader does with a
// field it has never heard of.
func (r *compactReader) skip(typ byte, depth int) error {
	if depth > compactDepthLimit {
		return r.fail("depth_exceeded")
	}
	switch typ {
	case 1, 2:
		return nil
	case 3:
		_, err := r.next()
		return err
	case 4, 5, 6:
		_, err := r.uvarint(64)
		return err
	case 7:
		if len(r.data)-r.pos < 8 {
			return r.fail("malformed")
		}
		r.pos += 8
		return nil
	case 8:
		_, err := r.bytes()
		return err
	case 9, 10:
		n, elem, err := r.anyListHeader()
		if err != nil {
			return err
		}
		for i := 0; i < n; i++ {
			if elem == 1 || elem == 2 {
				if _, err := r.next(); err != nil {
					return err
				}
				continue
			}
			if err := r.skip(elem, depth+1); err != nil {
				return err
			}
		}
		return nil
	case 11:
		at := r.pos
		u, err := r.uvarint(31)
		if err != nil {
			return err
		}
		if u == 0 {
			return nil
		}
		kv, err := r.next()
		if err != nil {
			return err
		}
		if u > uint64(len(r.data)-r.pos) {
			return r.failAt(at, "malformed")
		}
		for i := uint64(0); i < u; i++ {
			for _, t := range []byte{kv >> 4, kv & 0x0f} {
				if t == 1 || t == 2 {
					if _, err := r.next(); err != nil {
						return err
					}
				} else if err := r.skip(t, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	case 12:
		last := 0
		for {
			_, t, stop, err := r.fieldHeader(&last)
			if err != nil {
				return err
			}
			if stop {
				return nil
			}
			if err := r.skip(t, depth+1); err != nil {
				return err
			}
		}
	}
	return r.fail("malformed")
}

`

// compactGoFrame is the IPC-F1 framing. The definition every other compact
// definition includes owns it; it frames any record through AppendCompact.
const compactGoFrame = `// AppendFrame appends one IPC-F1 frame: the four-byte big-endian length of
// v's compact encoding, then the encoding.
func AppendFrame(out []byte, v interface{ AppendCompact([]byte) []byte }) []byte {
	at := len(out)
	out = v.AppendCompact(append(out, 0, 0, 0, 0))
	binary.BigEndian.PutUint32(out[at:], uint32(len(out)-at-4))
	return out
}

// ReadFrame reads one IPC-F1 frame from r into buf, growing it when needed,
// and returns the frame's body. A frame longer than limit is refused before
// any of its body is read.
func ReadFrame(r io.Reader, buf []byte, limit int) ([]byte, error) {
	var head [4]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(head[:])
	if uint64(n) > uint64(limit) {
		return nil, &Refusal{Word: "frame_too_large", Offset: 0}
	}
	if cap(buf) < int(n) {
		buf = make([]byte, n)
	}
	buf = buf[:n]
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

`

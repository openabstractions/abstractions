package main

import (
	"fmt"
	"strconv"
	"strings"
)

// A receiver reads one document from an inherited operating-system handle,
// decodes it with the definition's own reader, and maps the regions the
// document names through the shared language runtime's handle primitives
// (idl/LANGUAGE.md DEF-A14; idl/EXCEPTIONS.md, class E2). The generated code
// names no operating-system call: the runtime's primitives arrive as an
// injected table, as a transport does for a client.
//
// The document struct carries (receive = "<max bytes>"). One struct the
// document lists carries the region annotations:
//
//	map          = "<handle> <offset> <length> <kind>"
//	map_when     = "<enum field>=<member>"   a region only when it holds
//	map_readonly = "<bool field>"             true refuses the region
//	map_key      = "<string field>"           the name a caller looks it up by
//	device_span  = "<map_key field>"          device entries lie in their key's region
//	map_ready    = "<handle field> <member>"  the pipe an entry holding member waits on
//
// Every local="handle" field the document reaches is made non-inheritable on
// receipt and closed by release or by any refusal, so a refused document ends
// the loan the way an engine's exit does.
type receiver struct {
	Doc        *Struct
	Limit      int
	Handles    []Field // the document's own local="handle" fields
	List       Field   // the document field listing the regions
	Region     *Struct
	Handle     Field
	Offset     Field
	Length     Field
	Kind       Field // an enum field; its wire word names the backing
	When       Field // an enum field
	WhenMember Member
	Readonly   *Field
	Key        *Field
	// Span is the device_span field, nil without one. Entries whose When field
	// holds Device are a key's device spans: they ascend by Offset, are
	// disjoint and lie inside the Length of the first region of their key
	// (storage STO-N7).
	Span   *Field
	Device Member
	// Ready is the map_ready field, nil without one: an optional handle
	// present exactly on the entries whose When field holds ReadyMember.
	// It is the read end of a pipe whose one byte says the entry's bytes
	// are in place; WaitPart reads it.
	Ready       *Field
	ReadyMember Member
}

// receiverWords are the words a receiver says beside the definition's own
// refusal words, in the order it can reach them. The handle primitives
// answer handle, writable, size and map; the receiver itself the rest.
var receiverWords = []string{"document", "kind_absent", "writable", "overflow", "duplicate", "handle", "size", "map"}

// receiverOf answers the definition's receiver, nil when no struct asks for
// one, or the reason the annotations do not describe one.
func receiverOf(d *Definition) (*receiver, error) {
	var doc *Struct
	for i := range d.Structs {
		st := &d.Structs[i]
		if _, ok := st.Ann["receive"]; ok {
			if doc != nil {
				return nil, fmt.Errorf("structs %s and %s both carry receive; a definition has one received document", doc.Name, st.Name)
			}
			doc = st
		}
	}
	var region *Struct
	for i := range d.Structs {
		st := &d.Structs[i]
		for _, k := range []string{"map", "map_when", "map_readonly", "map_key", "device_span", "map_ready"} {
			if _, ok := st.Ann[k]; ok && st != region {
				if region != nil {
					return nil, fmt.Errorf("structs %s and %s both carry %s; a received document lists one region struct", region.Name, st.Name, k)
				}
				region = st
			}
		}
	}
	if doc == nil {
		if region != nil {
			return nil, fmt.Errorf("struct %s carries map annotations and no struct carries receive", region.Name)
		}
		return nil, nil
	}
	if !doc.Document {
		return nil, fmt.Errorf("struct %s carries receive and is not the definition's document", doc.Name)
	}
	limit, err := strconv.Atoi(doc.Ann["receive"])
	if err != nil || limit < 1 || limit > 1<<20 || strconv.Itoa(limit) != doc.Ann["receive"] {
		return nil, fmt.Errorf("struct %s: receive = %q; it is the largest document in bytes, 1..1048576", doc.Name, doc.Ann["receive"])
	}
	if region == nil {
		return nil, fmt.Errorf("struct %s carries receive and no struct carries map", doc.Name)
	}
	r := &receiver{Doc: doc, Limit: limit, Region: region}
	lists := 0
	for _, f := range doc.Fields {
		switch {
		case f.Ann["local"] == "handle":
			if f.Type != "i64" || f.Omit != "never" {
				return nil, fmt.Errorf("line %d: %s.%s is a received handle and is a required i64", f.Line, doc.Name, f.Name)
			}
			r.Handles = append(r.Handles, f)
		case listElement(f.Type) == region.Name:
			r.List = f
			lists++
		case d.IsStruct(f.Type) || d.Repeated(f.Type) != "":
			return nil, fmt.Errorf("line %d: %s.%s carries a record; a received document holds scalars and one list of %s", f.Line, doc.Name, f.Name, region.Name)
		}
	}
	if lists != 1 {
		return nil, fmt.Errorf("struct %s lists %s %d times; a received document lists its regions once", doc.Name, region.Name, lists)
	}
	field := func(name, role string) (Field, error) {
		for _, f := range region.Fields {
			if f.Name == name {
				return f, nil
			}
		}
		return Field{}, fmt.Errorf("struct %s: %s names %q, which is no field of it", region.Name, role, name)
	}
	parts := strings.Fields(region.Ann["map"])
	if len(parts) != 4 {
		return nil, fmt.Errorf("struct %s: map = %q; it names the handle, offset, length and kind fields", region.Name, region.Ann["map"])
	}
	if r.Handle, err = field(parts[0], "map"); err != nil {
		return nil, err
	}
	if r.Offset, err = field(parts[1], "map"); err != nil {
		return nil, err
	}
	if r.Length, err = field(parts[2], "map"); err != nil {
		return nil, err
	}
	if r.Kind, err = field(parts[3], "map"); err != nil {
		return nil, err
	}
	if r.Handle.Ann["local"] != "handle" || r.Handle.Type != "i64" || r.Handle.Omit != "never" {
		return nil, fmt.Errorf("line %d: %s.%s is the region's handle and is a required i64 with local = \"handle\"", r.Handle.Line, region.Name, r.Handle.Name)
	}
	for _, f := range []Field{r.Offset, r.Length} {
		if f.Type != "i64" || f.Omit != "never" || f.Ann["local"] != "" {
			return nil, fmt.Errorf("line %d: %s.%s bounds the region and is a required i64", f.Line, region.Name, f.Name)
		}
		lo, _, ok := fieldRange(f)
		if !ok || lo < 0 {
			return nil, fmt.Errorf("line %d: %s.%s bounds the region and declares a range from zero or above", f.Line, region.Name, f.Name)
		}
	}
	if fieldEnum(d, r.Kind) == nil {
		return nil, fmt.Errorf("line %d: %s.%s names the region's backing and is an enum", r.Kind.Line, region.Name, r.Kind.Name)
	}
	readyName, readyMember, hasReady := strings.Cut(region.Ann["map_ready"], " ")
	for _, f := range region.Fields {
		if f.Ann["local"] == "handle" && f.Name != r.Handle.Name && !(hasReady && f.Name == readyName) {
			return nil, fmt.Errorf("line %d: %s.%s is a second handle in a region; a region names one", f.Line, region.Name, f.Name)
		}
	}
	when := strings.SplitN(region.Ann["map_when"], "=", 2)
	if len(when) != 2 {
		return nil, fmt.Errorf("struct %s: map_when = %q; it is <enum field>=<member>", region.Name, region.Ann["map_when"])
	}
	if r.When, err = field(when[0], "map_when"); err != nil {
		return nil, err
	}
	en := fieldEnum(d, r.When)
	if en == nil || r.When.Omit != "never" {
		return nil, fmt.Errorf("line %d: %s.%s decides which entries are regions and is a required enum", r.When.Line, region.Name, r.When.Name)
	}
	found := false
	for _, m := range en.Members {
		if m.WireName() == when[1] {
			r.WhenMember, found = m, true
		}
	}
	if !found {
		return nil, fmt.Errorf("struct %s: map_when names %q, which %s does not declare", region.Name, when[1], en.Name)
	}
	if name, ok := region.Ann["map_readonly"]; ok {
		f, err := field(name, "map_readonly")
		if err != nil {
			return nil, err
		}
		if f.Type != "bool" {
			return nil, fmt.Errorf("line %d: %s.%s is map_readonly and is a bool", f.Line, region.Name, f.Name)
		}
		r.Readonly = &f
	}
	if name, ok := region.Ann["map_key"]; ok {
		f, err := field(name, "map_key")
		if err != nil {
			return nil, err
		}
		if f.Type != "string" || f.Omit != "never" {
			return nil, fmt.Errorf("line %d: %s.%s is map_key and is a required string", f.Line, region.Name, f.Name)
		}
		r.Key = &f
	}
	if name, ok := region.Ann["device_span"]; ok {
		if r.Key == nil || name != r.Key.Name {
			return nil, fmt.Errorf("struct %s: device_span = %q; it names the map_key field", region.Name, name)
		}
		found := false
		for _, m := range en.Members {
			if m.WireName() == "device" {
				r.Device, found = m, true
			}
		}
		if !found || r.Device.WireName() == r.WhenMember.WireName() {
			return nil, fmt.Errorf("struct %s: device_span needs a member device of %s besides %s", region.Name, en.Name, r.WhenMember.WireName())
		}
		if !structureRefusal(d.Refusals, "bad_value") {
			return nil, fmt.Errorf("struct %s: device_span refuses with bad_value, which the definition does not declare", region.Name)
		}
		r.Span = r.Key
	}
	if _, ok := region.Ann["map_ready"]; ok {
		if !hasReady || readyName == "" || readyMember == "" {
			return nil, fmt.Errorf("struct %s: map_ready = %q; it is \"<handle field> <member>\"", region.Name, region.Ann["map_ready"])
		}
		f, err := field(readyName, "map_ready")
		if err != nil {
			return nil, err
		}
		if f.Ann["local"] != "handle" || f.Type != "i64" || f.Omit != "absent" {
			return nil, fmt.Errorf("line %d: %s.%s is map_ready and is an optional i64 with local = \"handle\" and omit = \"absent\"", f.Line, region.Name, f.Name)
		}
		if r.Key == nil {
			return nil, fmt.Errorf("struct %s: map_ready needs map_key, the name WaitPart takes", region.Name)
		}
		found := false
		for _, m := range en.Members {
			if m.WireName() == readyMember {
				r.ReadyMember, found = m, true
			}
		}
		if !found || readyMember == r.WhenMember.WireName() {
			return nil, fmt.Errorf("struct %s: map_ready names %q, which %s does not declare besides %s", region.Name, readyMember, en.Name, r.WhenMember.WireName())
		}
		if !structureRefusal(d.Refusals, "bad_value") {
			return nil, fmt.Errorf("struct %s: map_ready refuses with bad_value, which the definition does not declare", region.Name)
		}
		r.Ready = &f
	}
	return r, nil
}

// fieldRange answers a field's declared range.
func fieldRange(f Field) (lo, hi int64, ok bool) {
	v, has := f.Ann["range"]
	if !has {
		return 0, 0, false
	}
	a, b, cut := strings.Cut(v, "..")
	if !cut {
		return 0, 0, false
	}
	var err error
	if lo, err = strconv.ParseInt(a, 10, 64); err != nil {
		return 0, 0, false
	}
	hi = 1<<63 - 1
	if b != "" {
		if hi, err = strconv.ParseInt(b, 10, 64); err != nil {
			return 0, 0, false
		}
	}
	return lo, hi, true
}

// fieldEnum answers the enum a field carries, before or after enumCarriers
// lowered it to its string carrier.
func fieldEnum(d *Definition, f Field) *Enum {
	if f.EnumType != nil {
		return f.EnumType
	}
	return d.Enum(f.Type)
}

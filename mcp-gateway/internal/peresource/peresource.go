// Package peresource adds named RCDATA resources to a Windows executable.
package peresource

import (
	"cmp"
	"encoding/binary"
	"errors"
	"slices"
	"unicode/utf16"
)

const rtRCData = 10

// WithNamedResource returns a copy of the Windows executable exe with name
// added as a named, language-neutral RCDATA resource, the layout rc.exe gives
// OA_APPLICATION_MANIFEST. See WithNamedResources.
func WithNamedResource(exe []byte, name string, data []byte) ([]byte, error) {
	return WithNamedResources(exe, map[string][]byte{name: data})
}

// WithNamedResources returns a copy of the unsigned PE32+ executable exe with
// each entry of named added as a named, language-neutral RCDATA resource. The
// resources the image already carries, such as the manifest the Go linker
// writes, are kept: the copy gets one new .rsrc section, appended at the end
// of the file, that holds the old and the new resources, and the resource
// directory names it. An added name replaces an existing RCDATA resource of
// the same name.
func WithNamedResources(exe []byte, named map[string][]byte) ([]byte, error) {
	bad := func(why string) ([]byte, error) { return nil, errors.New("manifest resources: " + why) }
	u16, u32 := binary.LittleEndian.Uint16, binary.LittleEndian.Uint32
	p16, p32 := binary.LittleEndian.PutUint16, binary.LittleEndian.PutUint32
	if len(exe) < 64 || string(exe[:2]) != "MZ" {
		return bad("not a PE image")
	}
	pe := int(u32(exe[60:]))
	if pe < 64 || pe+24 > len(exe) || string(exe[pe:pe+4]) != "PE\x00\x00" {
		return bad("no PE header")
	}
	count := int(u16(exe[pe+6:]))
	optSize := int(u16(exe[pe+20:]))
	opt := pe + 24
	if opt+optSize > len(exe) || u16(exe[opt:]) != 0x20b {
		return bad("only PE32+ images are supported")
	}
	sectionAlign, fileAlign := u32(exe[opt+32:]), u32(exe[opt+36:])
	headers := int(u32(exe[opt+60:]))
	dirs := opt + 112
	if u32(exe[opt+108:]) < 5 {
		return bad("too few data directories")
	}
	if u32(exe[dirs+32:]) != 0 || u32(exe[dirs+36:]) != 0 {
		return bad("the image is signed")
	}
	table := opt + optSize
	if table+(count+1)*40 > headers {
		return bad("no room for another section header")
	}
	var end uint32
	for i := 0; i < count; i++ {
		s := table + i*40
		if ra := int(u32(exe[s+20:])); u32(exe[s+16:]) != 0 && ra < table+(count+1)*40 {
			return bad("a section starts inside the headers")
		}
		vs, va := u32(exe[s+8:]), u32(exe[s+12:])
		if va+vs > end {
			end = va + vs
		}
	}
	// file maps an RVA range to the file bytes that hold it.
	file := func(rva, size uint32) ([]byte, bool) {
		for i := 0; i < count; i++ {
			s := table + i*40
			va, raw, off := u32(exe[s+12:]), u32(exe[s+16:]), u32(exe[s+20:])
			if rva >= va && uint64(rva)+uint64(size) <= uint64(va)+uint64(raw) && uint64(off)+uint64(raw) <= uint64(len(exe)) {
				return exe[off+rva-va : off+rva-va+size], true
			}
		}
		return nil, false
	}

	var all []resource
	if rva, size := u32(exe[dirs+16:]), u32(exe[dirs+20:]); rva != 0 || size != 0 {
		tree, ok := file(rva, size)
		if !ok {
			return bad("the resource directory lies outside the image")
		}
		existing, err := readTree(tree, rva, file)
		if err != nil {
			return bad(err.Error())
		}
		all = existing
	}
	for name, data := range named {
		key := resourceKey{name: name, named: true}
		all = slices.DeleteFunc(all, func(r resource) bool { return r.typ == (resourceKey{id: rtRCData}) && r.name == key })
		all = append(all, resource{typ: resourceKey{id: rtRCData}, name: key, data: data})
	}

	align := func(v, a uint32) uint32 { return (v + a - 1) &^ (a - 1) }
	va := align(end, sectionAlign)
	content := writeTree(all, va)

	raw := align(uint32(len(exe)), fileAlign)
	rawSize := align(uint32(len(content)), fileAlign)
	out := make([]byte, int(raw)+int(rawSize))
	copy(out, exe)
	copy(out[raw:], content)
	s := table + count*40
	copy(out[s:s+8], ".rsrc\x00\x00\x00")
	p32(out[s+8:], uint32(len(content)))
	p32(out[s+12:], va)
	p32(out[s+16:], rawSize)
	p32(out[s+20:], raw)
	p32(out[s+36:], 0x40000040) // initialized data, readable
	p16(out[pe+6:], uint16(count+1))
	p32(out[opt+56:], align(va+uint32(len(content)), sectionAlign))
	p32(out[dirs+16:], va)
	p32(out[dirs+20:], uint32(len(content)))
	return out, nil
}

// resourceKey is one level's entry: a name, or a numeric ID.
type resourceKey struct {
	name  string
	id    uint16
	named bool
}

func compareKeys(a, b resourceKey) int {
	if a.named != b.named {
		if a.named {
			return -1
		}
		return 1
	}
	if a.named {
		return slices.Compare(utf16.Encode([]rune(a.name)), utf16.Encode([]rune(b.name)))
	}
	return cmp.Compare(a.id, b.id)
}

// resource is one leaf of the three-level type, name, language tree.
type resource struct {
	typ, name resourceKey
	lang      uint16
	data      []byte
}

// readTree reads every leaf of the resource tree at rva, held in tree.
func readTree(tree []byte, rva uint32, file func(rva, size uint32) ([]byte, bool)) ([]resource, error) {
	u16, u32 := binary.LittleEndian.Uint16, binary.LittleEndian.Uint32
	malformed := errors.New("the existing resource directory is malformed")
	var out []resource
	var walk func(at uint32, level int, path [2]resourceKey) error
	walk = func(at uint32, level int, path [2]resourceKey) error {
		if uint64(at)+16 > uint64(len(tree)) || level > 2 {
			return malformed
		}
		n := int(u16(tree[at+12:])) + int(u16(tree[at+14:]))
		if uint64(at)+16+8*uint64(n) > uint64(len(tree)) {
			return malformed
		}
		for i := range n {
			e := at + 16 + 8*uint32(i)
			id, target := u32(tree[e:]), u32(tree[e+4:])
			key := resourceKey{id: uint16(id)}
			if id&0x80000000 != 0 {
				o := id &^ 0x80000000
				if uint64(o)+2 > uint64(len(tree)) {
					return malformed
				}
				units := int(u16(tree[o:]))
				if uint64(o)+2+2*uint64(units) > uint64(len(tree)) {
					return malformed
				}
				name := make([]uint16, units)
				for j := range name {
					name[j] = u16(tree[o+2+2*uint32(j):])
				}
				key = resourceKey{name: string(utf16.Decode(name)), named: true}
			}
			if target&0x80000000 != 0 {
				if level == 2 {
					return malformed
				}
				next := path
				next[level] = key
				if err := walk(target&^0x80000000, level+1, next); err != nil {
					return err
				}
				continue
			}
			if level != 2 || key.named || uint64(target)+16 > uint64(len(tree)) {
				return malformed
			}
			data, ok := file(u32(tree[target:]), u32(tree[target+4:]))
			if !ok {
				return malformed
			}
			out = append(out, resource{typ: path[0], name: path[1], lang: key.id, data: slices.Clone(data)})
		}
		return nil
	}
	return out, walk(0, 0, [2]resourceKey{})
}

// writeTree lays out the resource tree for all at section RVA va:
// directories, data entries, name strings, then 8-byte aligned data.
func writeTree(all []resource, va uint32) []byte {
	p16, p32 := binary.LittleEndian.PutUint16, binary.LittleEndian.PutUint32
	slices.SortFunc(all, func(a, b resource) int {
		if c := compareKeys(a.typ, b.typ); c != 0 {
			return c
		}
		if c := compareKeys(a.name, b.name); c != 0 {
			return c
		}
		return cmp.Compare(a.lang, b.lang)
	})
	type group struct {
		key      resourceKey
		children []group
		leaf     int
	}
	var types []group
	for i, r := range all {
		if len(types) == 0 || types[len(types)-1].key != r.typ {
			types = append(types, group{key: r.typ})
		}
		t := &types[len(types)-1]
		if len(t.children) == 0 || t.children[len(t.children)-1].key != r.name {
			t.children = append(t.children, group{key: r.name})
		}
		n := &t.children[len(t.children)-1]
		n.children = append(n.children, group{key: resourceKey{id: r.lang}, leaf: i})
	}
	// Directory offsets, breadth by level.
	at := 0
	dirAt := map[*group]int{}
	root := group{children: types}
	levels := [][]*group{{&root}}
	for level := 0; level < 3; level++ {
		var next []*group
		for _, g := range levels[level] {
			dirAt[g] = at
			at += 16 + 8*len(g.children)
			if level < 2 {
				for i := range g.children {
					next = append(next, &g.children[i])
				}
			}
		}
		levels = append(levels, next)
	}
	entryAt := at
	at += 16 * len(all)
	nameAt := map[string]int{}
	var names []string
	for _, r := range all {
		for _, k := range []resourceKey{r.typ, r.name} {
			if _, ok := nameAt[k.name]; k.named && !ok {
				nameAt[k.name] = at
				names = append(names, k.name)
				at += 2 + 2*len(utf16.Encode([]rune(k.name)))
			}
		}
	}
	dataAt := make([]int, len(all))
	for i, r := range all {
		at = (at + 7) &^ 7
		dataAt[i] = at
		at += len(r.data)
	}
	content := make([]byte, at)
	for _, name := range names {
		units := utf16.Encode([]rune(name))
		p16(content[nameAt[name]:], uint16(len(units)))
		for j, w := range units {
			p16(content[nameAt[name]+2+2*j:], w)
		}
	}
	for i, r := range all {
		e := entryAt + 16*i
		p32(content[e:], va+uint32(dataAt[i]))
		p32(content[e+4:], uint32(len(r.data)))
		copy(content[dataAt[i]:], r.data)
	}
	for level := 0; level < 3; level++ {
		for _, g := range levels[level] {
			d := dirAt[g]
			namedCount := 0
			for _, c := range g.children {
				if c.key.named {
					namedCount++
				}
			}
			p16(content[d+12:], uint16(namedCount))
			p16(content[d+14:], uint16(len(g.children)-namedCount))
			for i := range g.children {
				c := &g.children[i]
				e := d + 16 + 8*i
				if c.key.named {
					p32(content[e:], 0x80000000|uint32(nameAt[c.key.name]))
				} else {
					p32(content[e:], uint32(c.key.id))
				}
				if level < 2 {
					p32(content[e+4:], 0x80000000|uint32(dirAt[c]))
				} else {
					p32(content[e+4:], uint32(entryAt+16*c.leaf))
				}
			}
		}
	}
	return content
}

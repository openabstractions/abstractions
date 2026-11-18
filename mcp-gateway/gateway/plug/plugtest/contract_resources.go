package plugtest

import (
	"encoding/binary"
	"errors"
	"os"
	"slices"
)

// The names of the two resources OpenAbstractions reads from a plug's
// Windows program file: the application manifest and the Panel manifest.
const (
	ApplicationManifestResource = "OA_APPLICATION_MANIFEST"
	PanelManifestResource       = "OA_PANEL_MANIFEST"
)

// StampManifests writes into the unsigned Windows program at path, built
// without resources, its application manifest and Panel manifest as the
// named, language-neutral RCDATA resources OpenAbstractions reads, the
// layout rc.exe gives them.
func StampManifests(path string, application, panel []byte) error {
	exe, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	out, err := withNamedResources(exe, map[string][]byte{ApplicationManifestResource: application, PanelManifestResource: panel})
	if err != nil {
		return err
	}
	return os.WriteFile(path, out, 0o700)
}

// withNamedResources returns a copy of the PE32+ image exe with one added
// .rsrc section holding each entry of named as a named, language-neutral
// RCDATA resource. The image must carry no resource directory and no
// signature yet.
func withNamedResources(exe []byte, named map[string][]byte) ([]byte, error) {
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
	if u32(exe[dirs+16:]) != 0 || u32(exe[dirs+20:]) != 0 {
		return bad("the image already has resources")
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
	align := func(v, a uint32) uint32 { return (v + a - 1) &^ (a - 1) }
	va := align(end, sectionAlign)

	// Root (RT_RCDATA) -> named entries, sorted -> neutral language -> data.
	names := make([]string, 0, len(named))
	for name := range named {
		names = append(names, name)
	}
	slices.Sort(names)
	n := len(names)
	typeDir := 24
	langDirs := typeDir + 16 + 8*n
	dataEntries := langDirs + 24*n
	at := dataEntries + 16*n
	nameAt := make([]int, n)
	for i, name := range names {
		nameAt[i] = at
		at += 2 + 2*len(name)
	}
	dataAt := make([]int, n)
	for i, name := range names {
		at = (at + 7) &^ 7
		dataAt[i] = at
		at += len(named[name])
	}
	content := make([]byte, at)
	p16(content[14:], 1)
	p32(content[16:], 10)
	p32(content[20:], 0x80000000|uint32(typeDir))
	p16(content[typeDir+12:], uint16(n))
	for i, name := range names {
		e := typeDir + 16 + 8*i
		lang := langDirs + 24*i
		data := dataEntries + 16*i
		p32(content[e:], 0x80000000|uint32(nameAt[i]))
		p32(content[e+4:], 0x80000000|uint32(lang))
		p16(content[lang+14:], 1)
		p32(content[lang+16:], 0)
		p32(content[lang+20:], uint32(data))
		p32(content[data:], va+uint32(dataAt[i]))
		p32(content[data+4:], uint32(len(named[name])))
		p16(content[nameAt[i]:], uint16(len(name)))
		for j, c := range name {
			p16(content[nameAt[i]+2+2*j:], uint16(c))
		}
		copy(content[dataAt[i]:], named[name])
	}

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

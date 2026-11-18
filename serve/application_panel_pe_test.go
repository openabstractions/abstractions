package main

import "encoding/binary"

// namedResourcesPE is manifestPE with several named RCDATA resources, in
// order: an image carrying both OA_APPLICATION_MANIFEST and
// OA_PANEL_MANIFEST for the Panel manifest tests.
func namedResourcesPE(plus bool, names []string, payloads [][]byte) []byte {
	align := func(n int) int { return (n + 3) &^ 3 }
	n := len(names)
	nameDir := 24
	langDirs := nameDir + 16 + n*8
	dataEntries := langDirs + n*24
	at := dataEntries + n*16
	nameAt := make([]int, n)
	for i, name := range names {
		nameAt[i] = at
		at = align(at + 2 + 2*len(name))
	}
	payloadAt := make([]int, n)
	for i, p := range payloads {
		payloadAt[i] = at
		at = align(at + len(p))
	}
	rsrc := make([]byte, at)
	p16 := func(off int, v uint16) { binary.LittleEndian.PutUint16(rsrc[off:], v) }
	p32 := func(off int, v uint32) { binary.LittleEndian.PutUint32(rsrc[off:], v) }
	p16(14, 1)
	p32(16, 10)
	p32(20, 0x80000000|uint32(nameDir))
	p16(nameDir+12, uint16(n))
	for i, name := range names {
		e := nameDir + 16 + i*8
		p32(e, 0x80000000|uint32(nameAt[i]))
		p32(e+4, 0x80000000|uint32(langDirs+i*24))
		l := langDirs + i*24
		p16(l+14, 1)
		p32(l+16, 0)
		p32(l+20, uint32(dataEntries+i*16))
		d := dataEntries + i*16
		p32(d, uint32(4096+payloadAt[i]))
		p32(d+4, uint32(len(payloads[i])))
		p16(nameAt[i], uint16(len(name)))
		for j, c := range name {
			p16(nameAt[i]+2+j*2, uint16(c))
		}
		copy(rsrc[payloadAt[i]:], payloads[i])
	}
	optSize, dirs := 224, 96
	magic := uint16(0x10b)
	if plus {
		optSize, dirs, magic = 240, 112, 0x20b
	}
	const raw = 512
	size := (len(rsrc) + 511) &^ 511
	b := make([]byte, raw+size)
	q16 := func(off int, v uint16) { binary.LittleEndian.PutUint16(b[off:], v) }
	q32 := func(off int, v uint32) { binary.LittleEndian.PutUint32(b[off:], v) }
	copy(b, "MZ")
	q32(60, 128)
	copy(b[128:], "PE\x00\x00")
	q16(132, 0x8664)
	q16(134, 1)
	q16(148, uint16(optSize))
	q16(150, 2)
	q16(152, magic)
	q32(152+60, 512)
	q32(152+dirs-4, 16)
	q32(152+dirs+16, 4096)
	q32(152+dirs+20, uint32(len(rsrc)))
	s := 152 + optSize
	copy(b[s:], ".rsrc")
	q32(s+8, uint32(size))
	q32(s+12, 4096)
	q32(s+16, uint32(size))
	q32(s+20, raw)
	copy(b[raw:], rsrc)
	return b
}

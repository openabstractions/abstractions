package peresource

import (
	"bytes"
	"encoding/binary"
	"os"
	"runtime"
	"testing"
)

// A second stamp keeps the resources the first wrote, and an image that
// already has resources gains the new ones beside them.
func TestWithNamedResourcesKeepsExistingResources(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the test reads its own PE image")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	before := len(resources(t, exe))
	first, err := WithNamedResource(exe, "FIRST", []byte("one"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := WithNamedResources(first, map[string][]byte{"SECOND": []byte("two"), "FIRST": []byte("again")})
	if err != nil {
		t.Fatal(err)
	}
	got := resources(t, second)
	if len(got) != before+2 {
		t.Fatalf("%d resources, want %d", len(got), before+2)
	}
	found := map[string][]byte{}
	for _, r := range got {
		if r.typ == (resourceKey{id: rtRCData}) && r.name.named {
			found[r.name.name] = r.data
		}
	}
	if !bytes.Equal(found["FIRST"], []byte("again")) || !bytes.Equal(found["SECOND"], []byte("two")) {
		t.Fatalf("stamped resources %q", found)
	}
}

func resources(t *testing.T, exe []byte) []resource {
	t.Helper()
	u16, u32 := binary.LittleEndian.Uint16, binary.LittleEndian.Uint32
	pe := int(u32(exe[60:]))
	opt := pe + 24
	dirs := opt + 112
	rva, size := u32(exe[dirs+16:]), u32(exe[dirs+20:])
	if rva == 0 {
		return nil
	}
	count := int(u16(exe[pe+6:]))
	table := opt + int(u16(exe[pe+20:]))
	file := func(at, n uint32) ([]byte, bool) {
		for i := range count {
			s := table + i*40
			va, raw, off := u32(exe[s+12:]), u32(exe[s+16:]), u32(exe[s+20:])
			if at >= va && at+n <= va+raw {
				return exe[off+at-va : off+at-va+n], true
			}
		}
		return nil, false
	}
	tree, ok := file(rva, size)
	if !ok {
		t.Fatal("resource directory outside the image")
	}
	all, err := readTree(tree, rva, file)
	if err != nil {
		t.Fatal(err)
	}
	return all
}

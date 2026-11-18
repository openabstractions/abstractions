package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A runtime stopped during an update leaves the staged copy of its
// applications index beside it. The next start removes it, heals a leftover
// an earlier version set aside, sets a really unknown file aside, and the
// provider read stays complete.
func TestStartAfterAnInterruptedRegistryWriteKeepsTheProviderReadComplete(t *testing.T) {
	ctx := t.Context()
	state := t.TempDir()
	first := registration1459Directory(t, state)
	dir := first.v3.dir
	if err := first.v3.persistLocked(ctx, map[string]applicationV3Registration{}); err != nil {
		t.Fatal(err)
	}
	index, err := os.ReadFile(filepath.Join(dir, "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	leftover := filepath.Join(dir, "index.json.795070243.tmp")
	if err := os.WriteFile(leftover, index, 0o600); err != nil {
		t.Fatal(err)
	}
	earlier := filepath.Join(dir, "index.json.11.tmp")
	if err := os.WriteFile(earlier, index, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := setAsideItem(setAsideFolder(dir), setAsideMeta{Kind: "file", Name: "index.json.11.tmp", Reason: "applications@3: unexpected retained entry"}, nil, []string{earlier}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stray.bin"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	d := registration1459Directory(t, state)
	if _, _, _, err := d.programProviderSnapshot(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(leftover); !os.IsNotExist(err) {
		t.Fatalf("the interrupted write's leftover stayed: %v", err)
	}
	_, metas, err := readSetAsideItems(setAsideFolder(dir))
	if err != nil {
		t.Fatal(err)
	}
	if len(metas) != 1 || metas[0].Name != "stray.bin" {
		t.Fatalf("set-aside items %+v, want the unknown file alone", metas)
	}
	d.v3.loadHoldsLocked()
	if d.v3.holds.incomplete {
		t.Fatal("a set-aside file that held nothing left the Registry view incomplete")
	}
	p, _, _ := registry3LegacyFixture(t)
	p.registrationDirectory = func() *applicationDirectory { return d }
	var evidence providerReadEvidence
	if _, _, _, err := p.readDirectoryDeclarations(ctx, d, false, &evidence, true); err != nil {
		t.Fatal(err)
	}
	if evidence.incomplete {
		t.Fatal("the provider read was incomplete")
	}
}

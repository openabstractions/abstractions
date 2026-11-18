package product

import (
	"os"
	"path/filepath"
	"testing"
)

// The runtime's kin are the files of its own signer, on every platform: the
// same signer is kin, another signer, an empty runtime signer and a
// development signer beside a release signer are not.
func TestKinIsTheRuntimesSigner(t *testing.T) {
	dir := t.TempDir()
	files := map[string]publisher{
		"same":  {Key: "team:RUNTIME001"},
		"other": {Key: "team:SOMEONE001"},
		"dev":   {Key: "dev-key:0123"},
		"none":  {},
	}
	byPath := map[string]publisher{}
	for name, signer := range files {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		byPath[path] = signer
	}
	self := publisher{Key: "team:RUNTIME001"}
	savedFile, savedHeld, savedSelf := fileSigner, heldSigner, readSelfSigner
	reset := func() {
		signerMu.Lock()
		runningSigner = nil
		clear(fileSigners)
		signerMu.Unlock()
	}
	t.Cleanup(func() { fileSigner, heldSigner, readSelfSigner = savedFile, savedHeld, savedSelf; reset() })
	fileSigner = func(path string) publisher { return byPath[path] }
	heldSigner = func(f *os.File) publisher { return byPath[f.Name()] }
	readSelfSigner = func() publisher { return self }
	reset()
	held := func(name string) bool {
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		return SameSignerHeld(f)
	}
	for name, want := range map[string]bool{"same": true, "other": false, "dev": false, "none": false} {
		path := filepath.Join(dir, name)
		if got := SameSigner(path); got != want {
			t.Errorf("%s: kin %v, want %v", name, got, want)
		}
		if got := held(name); got != want {
			t.Errorf("%s held: kin %v, want %v", name, got, want)
		}
	}
	self = publisher{}
	reset()
	if SameSigner(filepath.Join(dir, "none")) || SameSigner(filepath.Join(dir, "same")) {
		t.Error("an unsigned runtime vouches")
	}
}

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-storage/go/modelpack"
)

// TestHeldFilePlaceLinksOnceAndLeavesWithTheFile gives a downloaded file a
// name in the runtime's held folder through the real model catalogue: the
// name is a hard link to the same file, a second pass makes nothing new, a
// hostile offer name becomes the digest's own name, the person's removal
// takes every name, and a sweep removes only what lies inside the folder.
func TestHeldFilePlaceLinksOnceAndLeavesWithTheFile(t *testing.T) {
	state := t.TempDir()
	results := filepath.Join(state, "download", "results")
	if err := os.MkdirAll(results, 0o700); err != nil {
		t.Fatal(err)
	}
	body := append([]byte("GGUF\x03\x00\x00\x00"), make([]byte, 120)...)
	sum := sha256.Sum256(body)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	plain := filepath.Join(results, "job-1")
	if err := os.WriteFile(plain, body, 0o600); err != nil {
		t.Fatal(err)
	}
	catalogue, err := modelpack.OpenCatalogue(modelpack.CatalogueOptions{Dir: filepath.Join(state, "catalogue"), Context: t.Context(),
		PathReaders: func(string) bool { return false }})
	if err != nil {
		t.Fatal(err)
	}
	if err := catalogue.RecordPlain(plain, digest, int64(len(body))); err != nil {
		t.Fatal(err)
	}
	var logged []string
	h := heldPlaces{root: filepath.Join(state, "held"), names: catalogue, logf: func(f string, a ...any) { logged = append(logged, f) }}

	store, object, ok := h.place(digest, plain, "poet.gguf")
	if !ok || store != "oa-models" || object != digest[7:]+"/poet.gguf" {
		t.Fatalf("place = %q %q %v, logged %q", store, object, ok, logged)
	}
	target := filepath.Join(h.root, filepath.FromSlash(object))
	if same, err := identity.SameFile(target, plain); err != nil || !same {
		t.Fatalf("the held name is not the downloaded file: %v %v", same, err)
	}
	before, _ := os.Stat(target)
	if _, again, ok := h.place(digest, plain, "poet.gguf"); !ok || again != object {
		t.Fatalf("second place = %q %v", again, ok)
	}
	after, _ := os.Stat(target)
	if !before.ModTime().Equal(after.ModTime()) || before.Size() != after.Size() {
		t.Fatal("a second pass replaced the held name")
	}

	for _, hostile := range []string{`..\..\escape.gguf`, "../escape.gguf", "CON.gguf", "lpt1.safetensors", "poet.exe", "a\x01b.gguf", "c:poet.gguf", "poet.gguf.", ""} {
		_, got, ok := h.place(digest, plain, hostile)
		if !ok || got != object {
			t.Errorf("hostile name %q placed as %q %v", hostile, got, ok)
		}
	}
	if _, err := os.Stat(filepath.Join(state, "escape.gguf")); err == nil {
		t.Fatal("a hostile name escaped the held folder")
	}

	// An orphan of a pass that stopped, and a link leading outside the
	// folder, are removed; the outside stays.
	outside := filepath.Join(state, "outside")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	keepMe := filepath.Join(outside, "keep.gguf")
	if err := os.WriteFile(keepMe, body, 0o600); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(h.root, strings.Repeat("0", 64))
	if err := os.MkdirAll(orphan, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(keepMe, filepath.Join(orphan, "left.gguf")); err != nil {
		t.Fatal(err)
	}
	//unchecked: an account that may not make symbolic links tests the rest
	_ = os.Symlink(outside, filepath.Join(h.root, strings.Repeat("1", 64)))
	h.sweep(map[string]bool{heldPlaceKey(digest): true})
	if _, err := os.Lstat(orphan); err == nil {
		t.Error("the orphan name stayed")
	}
	if _, err := os.Lstat(filepath.Join(h.root, strings.Repeat("1", 64))); err == nil {
		t.Error("the link in the held folder stayed")
	}
	if _, err := os.Stat(keepMe); err != nil {
		t.Fatalf("the sweep reached outside the held folder: %v", err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("the sweep took a kept name: %v", err)
	}

	// A results folder on another volume cannot be linked: the file has
	// no place, and nothing is copied.
	far := h
	far.root = filepath.Join(state, "explicit-root", heldPlacesDir)
	far.link = func(string, string) error { return &os.LinkError{Op: "link", Err: errors.New("not the same device")} }
	if _, _, ok := far.place(digest, plain, "poet.gguf"); ok {
		t.Fatal("a file that cannot be linked has a place")
	}
	if entries, _ := os.ReadDir(filepath.Join(far.root, digest[7:])); len(entries) != 0 {
		t.Fatalf("a file that cannot be linked left %d names", len(entries))
	}

	// The person's removal takes every name the catalogue recorded, the
	// held ones with them.
	if _, err := catalogue.Remove(t.Context(), digest, nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{plain, target} {
		if _, err := os.Lstat(name); err == nil {
			t.Errorf("%s stayed after the removal", name)
		}
	}
}

// TestAHeldNameThatIsTheLastNameOfItsFileStays deletes a download's result
// by hand while its held name stands, then lets the recipe leave: two
// sweeps keep the held file, which is now the file's last name, and say so
// once.
func TestAHeldNameThatIsTheLastNameOfItsFileStays(t *testing.T) {
	state := t.TempDir()
	body := append([]byte("GGUF\x03\x00\x00\x00"), make([]byte, 64)...)
	sum := sha256.Sum256(body)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	plain := filepath.Join(state, "results", "job-1")
	if err := os.MkdirAll(filepath.Dir(plain), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plain, body, 0o600); err != nil {
		t.Fatal(err)
	}
	var logged []string
	h := heldPlaces{root: filepath.Join(state, "held"), logf: func(f string, a ...any) { logged = append(logged, f) }}
	_, object, ok := h.place(digest, plain, "poet.gguf")
	if !ok {
		t.Fatalf("no place: %q", logged)
	}
	if err := os.Remove(plain); err != nil {
		t.Fatal(err)
	}
	held := filepath.Join(h.root, filepath.FromSlash(object))
	for range 2 {
		h.sweep(map[string]bool{})
		if _, err := os.Stat(held); err != nil {
			t.Fatalf("a sweep removed the last name of the file: %v", err)
		}
	}
	said := 0
	for _, line := range logged {
		if strings.Contains(line, "last name") {
			said++
		}
	}
	if said != 1 {
		t.Errorf("the kept last name was logged %d times, want once: %q", said, logged)
	}
}

// TestAHeldNameTakesTheWholeDigestAndTheNameOnDisk places two files whose
// digests share their first 16 hex characters: each keeps its own folder.
// A second offer of the first file under another spelling gets the name
// already on disk. Under a long folder with a long file name, the file is
// linked or has no place; it is never copied.
func TestAHeldNameTakesTheWholeDigestAndTheNameOnDisk(t *testing.T) {
	state := t.TempDir()
	h := heldPlaces{root: filepath.Join(state, "held")}
	write := func(name string, body []byte) string {
		path := filepath.Join(state, name)
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	a := write("a", append([]byte("GGUF\x03\x00\x00\x00"), 'a'))
	b := write("b", append([]byte("GGUF\x03\x00\x00\x00"), 'b'))
	prefix := strings.Repeat("ab", 8)
	da, db := "sha256:"+prefix+strings.Repeat("1", 48), "sha256:"+prefix+strings.Repeat("2", 48)
	_, oa, ok := h.place(da, a, "same.gguf")
	if !ok {
		t.Fatal("the first file has no place")
	}
	_, ob, ok := h.place(db, b, "same.gguf")
	if !ok || ob == oa {
		t.Fatalf("the second digest took %q %v, the first has %q", ob, ok, oa)
	}
	if same, err := identity.SameFile(filepath.Join(h.root, filepath.FromSlash(oa)), a); err != nil || !same {
		t.Fatalf("the first name no longer names the first file: %v %v", same, err)
	}
	if _, again, ok := h.place(da, a, "Other-Spelling.gguf"); !ok || again != oa {
		t.Fatalf("another spelling of the first file placed as %q %v, want %q", again, ok, oa)
	}

	deep := filepath.Join(state, strings.Repeat("d", 120), strings.Repeat("e", 120))
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatal(err)
	}
	long := heldPlaces{root: filepath.Join(deep, "held")}
	name := strings.Repeat("n", 190) + ".gguf"
	if _, object, ok := long.place(da, a, name); ok {
		if same, err := identity.SameFile(filepath.Join(long.root, filepath.FromSlash(object)), a); err != nil || !same {
			t.Fatalf("the long name %s is not the file: %v %v", object, same, err)
		}
	} else if entries, _ := os.ReadDir(filepath.Join(long.root, da[7:])); len(entries) != 0 {
		t.Fatalf("a file with no place left %d names", len(entries))
	}
}

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-storage/go/modelpack"
	"golang.org/x/sys/windows"
)

// mapFile maps the file at path for reading and shares it for reading
// only, as a loader such as llama.cpp holds a model,
// and answers the unmapping.
func mapFile(t *testing.T, path string) func() {
	t.Helper()
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ,
		nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	m, err := windows.CreateFileMapping(h, nil, windows.PAGE_READONLY, 0, 0, nil)
	if err != nil {
		windows.CloseHandle(h)
		t.Fatal(err)
	}
	view, err := windows.MapViewOfFile(m, windows.FILE_MAP_READ, 0, 0, 0)
	if err != nil {
		windows.CloseHandle(m)
		windows.CloseHandle(h)
		t.Fatal(err)
	}
	done := false
	unmap := func() {
		if done {
			return
		}
		done = true
		windows.UnmapViewOfFile(view)
		windows.CloseHandle(m)
		windows.CloseHandle(h)
	}
	t.Cleanup(unmap)
	return unmap
}

// A damaged file whose other name a loader holds mapped stays while it is
// mapped: a pass ends, writes nothing new, and starts no other pass. After
// the unmapping, the next event, a new damage, runs one pass that replaces
// it.
func TestDamagedModelHeldMappedWaitsForTheLoansEnd(t *testing.T) {
	b := newRefetchBed(t)
	body := bf16Safetensors()
	digest := sha256Digest(body)
	b.download("model.safetensors", body, packTestOperator)
	plain := b.entryOf(digest, 1).Representations[0].Path
	op := b.finalOpOf(plain)
	if err := os.Chmod(plain, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(plain, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{body[len(body)-1] ^ 0xff}, int64(len(body)-1)); err != nil {
		t.Fatal(err)
	}
	f.Close()
	c, _ := b.catalogue()
	if err := c.MarkPlainDamaged(plain, digest, int64(len(body))); err != nil {
		t.Fatal(err)
	}
	// The loader reads the model under another name of the same file.
	named := filepath.Join(t.TempDir(), "model.safetensors")
	if err := os.Link(plain, named); err != nil {
		t.Fatal(err)
	}
	if _, err := c.RecordName(named); err != nil {
		t.Fatal(err)
	}
	unmap := mapFile(t, named)
	passed := func(n int64) {
		for b.damage.passes.Load() <= n {
			select {
			case <-waitLimit(t).Done():
				t.Fatalf("no pass ran; log: %s", b.allLogs())
			case <-time.After(hostTestFilePollInterval):
			}
		}
	}
	// A load marks the damage; the settle it wakes runs a pass.
	n := b.damage.passes.Load()
	b.packing.catalogueChanged()
	passed(n)
	var fresh string
	for fresh == "" {
		if e, ok := c.Lookup(digest); ok {
			for _, r := range e.Representations {
				if !r.Damaged && r.Path != plain {
					fresh = r.Path
				}
			}
		}
		if fresh != "" {
			break
		}
		select {
		case <-waitLimit(t).Done():
			t.Fatalf("the new download was not recorded; log: %s", b.allLogs())
		case <-time.After(hostTestFilePollInterval):
		}
	}
	b.proveHere(t, digest, int64(len(body)), fresh)

	// A new damage of another file wakes a pass over every damage; the
	// mapped name refuses its replacement.
	n = b.damage.passes.Load()
	b.damageAnother(t, c, "first.gguf")
	passed(n)
	// The passes the download's end and the settles started run out.
	for {
		n = b.damage.passes.Load()
		if !b.damage.passOnChange(t.Context(), c) && b.damage.passes.Load() == n {
			break
		}
	}
	before, _ := c.Lookup(digest)
	n = b.damage.passes.Load()
	if b.damage.passOnChange(t.Context(), c) {
		t.Fatalf("a pass started on its own write; log: %s", b.allLogs())
	}
	if after, _ := c.Lookup(digest); !reflect.DeepEqual(before, after) {
		t.Fatalf("a pass over a mapped file wrote %+v over %+v", after, before)
	}
	if got := b.damage.passes.Load(); got != n {
		t.Fatalf("%d more passes while the file stayed mapped", got-n)
	}
	if _, err := os.Stat(plain); err != nil {
		t.Fatalf("the damaged file left while its other name was mapped: %v; log: %s", err, b.allLogs())
	}

	// After the unmapping, the next event, here a new damage, replaces it.
	unmap()
	n = b.damage.passes.Load()
	b.damageAnother(t, c, "second.gguf")
	for {
		if _, err := os.Lstat(plain); os.IsNotExist(err) {
			break
		}
		select {
		case <-waitLimit(t).Done():
			t.Fatalf("the damaged file stayed after the unmapping; log: %s", b.allLogs())
		case <-time.After(hostTestFilePollInterval):
		}
	}
	passed(n)
	if got := b.damage.passes.Load(); got != n+1 {
		t.Fatalf("%d passes after the unmapping", got-n)
	}
	if s := b.successors(op); len(s) != 1 || b.restarts() != 1 {
		t.Fatalf("%d new downloads of %s, %d in all", len(s), op, b.restarts())
	}
}

// finalOpOf is the download operation whose result is path.
func (r *refetchBed) finalOpOf(path string) string {
	return filepath.Base(path)
}

// allLogs is the runtime's and the catalogue's log.
func (r *refetchBed) allLogs() string {
	return r.said.String() + "\n" + fmt.Sprint(r.logs)
}

// damageAnother marks another app's model file name damaged, as a load
// does, and wakes the settle that runs a pass.
func (r *refetchBed) damageAnother(t *testing.T, c *modelpack.Catalogue, name string) {
	t.Helper()
	q := q8GGUF()
	q = append(q, []byte(name)...)
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, q, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.MarkPlainDamaged(path, sha256Digest(q), int64(len(q))); err != nil {
		t.Fatal(err)
	}
	r.packing.catalogueChanged()
}

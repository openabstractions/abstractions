//go:build linux

package main

import (
	"crypto/sha256"
	"encoding/gob"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug/plugtest/internal/placewire"
)

// newTestPlacer is a placer below a test folder, with a sibling folder whose
// name begins with the placer's own.
func newTestPlacer(t *testing.T) (*placer, string) {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "oa-x")
	sibling := filepath.Join(dir, "oa-xy")
	for _, folder := range []string{root, sibling} {
		if err := os.Mkdir(folder, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(sibling, "f"), []byte("kept"), 0o644); err != nil {
		t.Fatal(err)
	}
	return &placer{root: root, held: map[[sha256.Size]byte]string{}, made: map[string]bool{}, placed: map[string]bool{}}, sibling
}

// placeEntries sends one request with entries to the placer over a pipe and
// answers the placement folder or the placer's error.
func placeEntries(t *testing.T, p *placer, into string, entries ...placewire.Entry) (string, error) {
	t.Helper()
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	sent := make(chan error, 1)
	go func() {
		out, in := gob.NewEncoder(client), gob.NewDecoder(client)
		if err := out.Encode(placewire.Request{Into: into}); err != nil {
			sent <- err
			return
		}
		for _, entry := range entries {
			if err := out.Encode(entry); err != nil {
				sent <- err
				return
			}
			if entry.Folder {
				continue
			}
			var want placewire.Want
			if err := in.Decode(&want); err != nil {
				sent <- err
				return
			}
			if want.Send && entry.Size > 0 {
				if err := out.Encode(placewire.Data{Bytes: []byte("data")}); err != nil {
					sent <- err
					return
				}
			}
		}
		sent <- out.Encode(placewire.Entry{End: true})
	}()
	folder, err := p.place(gob.NewDecoder(server), gob.NewEncoder(server))
	server.Close()
	<-sent
	return folder, err
}

func fileEntry(name string) placewire.Entry {
	return placewire.Entry{Path: name, Size: 4, Sum: sha256.Sum256([]byte("data"))}
}

func TestRemoveTakesOnlyWhatThisPlacerPlaced(t *testing.T) {
	p, sibling := newTestPlacer(t)
	folder, err := placeEntries(t, p, "", placewire.Entry{Path: "sub", Folder: true}, fileEntry("sub/file"), fileEntry("top"))
	if err != nil {
		t.Fatal(err)
	}
	refused := []string{
		"/etc/passwd",
		filepath.Join(sibling, "f"),
		p.root + "y/f",
		folder + "/../../oa-xy/f",
		folder + "/sub/../top",
		folder + "/sub/",
		p.root,
		folder,
		filepath.Join(folder, "missing"),
	}
	for _, target := range refused {
		if err := p.remove(target); err == nil || !strings.Contains(err.Error(), "nothing this placer placed") {
			t.Errorf("remove %q: %v; want a refusal", target, err)
		}
	}
	if data, err := os.ReadFile(filepath.Join(sibling, "f")); err != nil || string(data) != "kept" {
		t.Fatalf("the sibling's file after the refusals: %q %v", data, err)
	}
	for _, kept := range []string{folder, filepath.Join(folder, "top"), filepath.Join(folder, "sub", "file")} {
		if _, err := os.Lstat(kept); err != nil {
			t.Fatalf("%s after the refusals: %v", kept, err)
		}
	}
	if err := p.remove(filepath.Join(folder, "sub")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(folder, "sub")); !os.IsNotExist(err) {
		t.Fatalf("the removed folder: %v", err)
	}
	if err := p.remove(filepath.Join(folder, "sub", "file")); err == nil {
		t.Fatal("a file of a removed folder was removed again")
	}
	if err := p.remove(filepath.Join(folder, "top")); err != nil {
		t.Fatal(err)
	}
}

func TestPlaceRefusesPathsOutOfItsFolderAndLinks(t *testing.T) {
	p, sibling := newTestPlacer(t)
	for _, name := range []string{"", ".", "..", "../oa-xy/f", "a/../../x", "/etc/x", "a//b", "a/./b"} {
		if _, err := placeEntries(t, p, "", fileEntry(name)); err == nil || !strings.Contains(err.Error(), "no plain relative path") {
			t.Errorf("entry %q: %v; want a refusal", name, err)
		}
	}
	folder, err := placeEntries(t, p, "", placewire.Entry{Path: "sub", Folder: true})
	if err != nil {
		t.Fatal(err)
	}
	// A link inside the placement, as root could only find it if something
	// else made it: the placer neither writes through it nor replaces it.
	if err := os.Symlink(sibling, filepath.Join(folder, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(sibling, "g"), filepath.Join(folder, "sub", "file")); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []placewire.Entry{
		fileEntry("link/f2"),
		{Path: "link/d", Folder: true},
		fileEntry("sub/file"),
		fileEntry("link"),
		{Path: "link", Folder: true},
	} {
		if _, err := placeEntries(t, p, folder, entry); err == nil {
			t.Errorf("entry %q through a link was placed", entry.Path)
		}
	}
	names, err := os.ReadDir(sibling)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || names[0].Name() != "f" {
		t.Fatalf("the sibling folder after the link entries holds %v", names)
	}
}

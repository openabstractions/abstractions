package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

// heldImageCopy copies this test program into a fresh folder and returns it.
func heldImageCopy(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	program := filepath.Join(t.TempDir(), "oa-test-integration.exe")
	out, err := os.Create(program)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	return program
}

func TestHeldImageSharesDeletionOnlyInAMachineOwnedFolder(t *testing.T) {
	cases := []struct {
		name  string
		proof func(*os.File, string) error
		moves bool
	}{
		{"machine owned", func(*os.File, string) error { return nil }, true},
		{"person's folder", heldImageMachineOwned, false},
		{"unproven", func(*os.File, string) error { return errors.New("not proven") }, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			restore := heldImageMachineOwned
			heldImageMachineOwned = c.proof
			t.Cleanup(func() { heldImageMachineOwned = restore })
			program := heldImageCopy(t)
			held, err := openHeldApplicationImage(t.Context(), fileid.Self, program)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Close()
			err = os.Rename(program, program+".aside-1")
			if !c.moves {
				if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
					t.Fatalf("rename while held = %v; want a sharing violation", err)
				}
				if err := held.Recheck(t.Context()); err != nil {
					t.Fatalf("recheck after a refused rename: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("rename while held: %v", err)
			}
			if key, err := fileid.FileKeyOf(held.file); err != nil || key != held.key {
				t.Fatalf("held key after rename = %q, %v; want %q", key, err, held.key)
			}
			if err := held.Recheck(t.Context()); err == nil {
				t.Fatal("recheck accepted a program whose name moved")
			}
			if f, err := os.OpenFile(program+".aside-1", os.O_WRONLY, 0); err == nil {
				f.Close()
				t.Fatal("the shared hold let a writer in")
			}
		})
	}
}

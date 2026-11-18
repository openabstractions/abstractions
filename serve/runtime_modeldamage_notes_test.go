package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The damage-told folder earlier builds kept in the model store goes at
// start with the notes they wrote; a file of another name keeps the folder.
func TestOldDamageNotesFolderIsRemovedOnce(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		store := t.TempDir()
		dir := filepath.Join(store, "damage-told")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		key := strings.Repeat("ab", 32)
		for _, n := range []string{key, key + ".download"} {
			if err := os.WriteFile(filepath.Join(dir, n), []byte("fetch\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if foreign {
			if err := os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		removeOldDamageNotes(store, t.Logf)
		_, err := os.Lstat(dir)
		switch {
		case !foreign && !os.IsNotExist(err):
			t.Fatalf("the old folder stayed: %v", err)
		case foreign:
			if _, err := os.Stat(filepath.Join(dir, "keep.txt")); err != nil {
				t.Fatalf("a file of another name went: %v", err)
			}
			if _, err := os.Stat(filepath.Join(dir, key)); !os.IsNotExist(err) {
				t.Fatalf("an old note stayed: %v", err)
			}
		}
	}
}

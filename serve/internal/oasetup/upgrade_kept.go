package oasetup

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// UpgradeKeptAfterMove narrows the programs a begin step keeps running to
// those whose files left their names in every folder's tools. A program the
// move skipped (the tools folder was let go, the record or the installer's
// admission failed, or no earlier package vouched for its bytes) still has its
// file at its name, and it stops with the rest so the update meets no file in
// use.
func UpgradeKeptAfterMove(kept, folders []string, atName func(string) bool) []string {
	var out []string
	for _, name := range kept {
		moved := true
		for _, folder := range folders {
			if atName(filepath.Join(folder, "tools", name)) {
				moved = false
				break
			}
		}
		if moved {
			out = append(out, name)
		}
	}
	return out
}

// upgradeFileAtName reports whether a file stands at path. A file that
// cannot be read counts as standing.
func upgradeFileAtName(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

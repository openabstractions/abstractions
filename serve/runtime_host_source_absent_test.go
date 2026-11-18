package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// A source that cannot be read keeps the last view unless it is missing or
// no folder. A link to a folder reads as the folder it names, as the read
// itself does.
func TestHostSourceAbsentFollowsALinkToAFolder(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "models")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "linked")
	if err := os.Symlink(folder, link); err != nil {
		t.Skipf("not run: this account cannot make a link: %v", err)
	}
	unreadable := &fs.PathError{Op: "open", Path: link, Err: fs.ErrPermission}
	if hostSourceAbsent(link, unreadable) {
		t.Error("an unreadable linked folder read as absent; it keeps the last view")
	}
	if hostSourceAbsent(folder, unreadable) {
		t.Error("an unreadable folder read as absent")
	}
	if !hostSourceAbsent(file, errors.New("not a directory")) {
		t.Error("a plain file read as a folder")
	}
	if !hostSourceAbsent(filepath.Join(root, "gone"), fs.ErrNotExist) {
		t.Error("a missing folder did not read as absent")
	}
}

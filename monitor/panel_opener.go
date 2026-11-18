package main

import (
	"errors"
	"io/fs"
	"path"
)

// panelOpeners are the programs that open the Panel's page on Linux, by
// absolute path, in the order they are tried. PATH is never read.
var panelOpeners = [][]string{
	{"/usr/bin/xdg-open"},
	{"/usr/bin/gio", "open"},
}

// errNoPanelOpener says no opener is present and owned by root.
var errNoPanelOpener = errors.New("no root-owned /usr/bin/xdg-open or /usr/bin/gio opens the Linux Panel")

// panelOpenerFS reads what the opener check needs: a path with its links
// resolved, and a file's mode and owner without following a link.
type panelOpenerFS struct {
	resolve func(string) (string, error)
	lstat   func(string) (fs.FileMode, uint32, error)
}

// panelOpener returns the first opener whose program, after its links are
// resolved, is a regular executable file that root owns and no one else may
// write, in folders of which the same holds.
func panelOpener(files panelOpenerFS) ([]string, error) {
	for _, opener := range panelOpeners {
		if rootOwnedProgram(files, opener[0]) {
			return opener, nil
		}
	}
	return nil, errNoPanelOpener
}

func rootOwnedProgram(files panelOpenerFS, program string) bool {
	real, err := files.resolve(program)
	if err != nil || !path.IsAbs(real) {
		return false
	}
	mode, uid, err := files.lstat(real)
	if err != nil || !mode.IsRegular() || mode.Perm()&0o111 == 0 || !rootOnly(mode, uid) {
		return false
	}
	for dir := path.Dir(real); ; dir = path.Dir(dir) {
		mode, uid, err := files.lstat(dir)
		if err != nil || !mode.IsDir() || !rootOnly(mode, uid) {
			return false
		}
		if parent := path.Dir(dir); parent == dir {
			return true
		}
	}
}

// rootOnly is true when root owns a file and neither its group nor others
// may write it.
func rootOnly(mode fs.FileMode, uid uint32) bool {
	return uid == 0 && mode.Perm()&0o022 == 0
}

//go:build !windows

package main

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
)

// privateCrashFile creates an empty file in dir that only this process and
// the children it passes the file to can reach: it is created exclusively
// under a random name and unlinked at once.
func privateCrashFile(dir, prefix string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, prefix+"-"+hex.EncodeToString(random[:])+".tmp")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	if err := os.Remove(path); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// crashLaunch is the crash files one launch passes its child as descriptors
// 3, 4 and on, its only extra files. owned are files the launch closes once
// it returned.
type crashLaunch struct {
	files []*os.File
	owned []*os.File
}

// pass adds f and answers the descriptor the child names it by. The
// descriptor keeps f's access; readOnly is a Windows refinement.
func (l *crashLaunch) pass(f *os.File, readOnly bool) (string, error) {
	l.files = append(l.files, f)
	return strconv.Itoa(2 + len(l.files)), nil
}

// command makes cmd inherit the files.
func (l *crashLaunch) command(cmd *exec.Cmd) { cmd.ExtraFiles = append(cmd.ExtraFiles, l.files...) }

// close closes the owned files once the launch returned; the caller keeps
// the others.
func (l *crashLaunch) close() {
	for _, f := range l.owned {
		//unchecked: closing a private file this launch made
		f.Close()
	}
	l.files, l.owned = nil, nil
}

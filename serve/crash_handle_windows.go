package main

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"

	"golang.org/x/sys/windows"
)

// privateCrashFile creates an empty file in dir that only this process and
// the children it passes the file to can reach. Its name is random and
// opened for no sharing, so no other process opens it by name, and it is
// deleted once the last handle to it closes.
func privateCrashFile(dir, prefix string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, prefix+"-"+hex.EncodeToString(random[:])+".tmp")
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.DELETE, 0, nil,
		windows.CREATE_NEW, windows.FILE_ATTRIBUTE_TEMPORARY|windows.FILE_FLAG_DELETE_ON_CLOSE, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

// crashLaunch is the crash handles one launch passes its child: inheritable
// duplicates the child receives at the same values, through the launch's
// handle list. owned are files the launch closes once it returned.
type crashLaunch struct {
	handles []windows.Handle
	owned   []*os.File
}

// pass duplicates f for the child, with read access only when readOnly and
// write access only otherwise, and answers the value the child names it by.
// The child's handle never carries DELETE, so it can neither rename the
// file nor clear its delete-on-close.
func (l *crashLaunch) pass(f *os.File, readOnly bool) (string, error) {
	access := uint32(windows.FILE_GENERIC_WRITE)
	if readOnly {
		access = windows.FILE_GENERIC_READ
	}
	var dup windows.Handle
	self := windows.CurrentProcess()
	if err := windows.DuplicateHandle(self, windows.Handle(f.Fd()), self, &dup, access, true, 0); err != nil {
		return "", err
	}
	l.handles = append(l.handles, dup)
	return strconv.FormatUint(uint64(dup), 10), nil
}

// inherit lists the handles for the launch's handle list.
func (l *crashLaunch) inherit() []uintptr {
	var list []uintptr
	for _, h := range l.handles {
		list = append(list, uintptr(h))
	}
	return list
}

// command makes cmd inherit the handles.
func (l *crashLaunch) command(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	for _, h := range l.handles {
		cmd.SysProcAttr.AdditionalInheritedHandles = append(cmd.SysProcAttr.AdditionalInheritedHandles, syscall.Handle(h))
	}
}

// close closes this process's duplicates and owned files once the launch
// returned; the child holds its own handles.
func (l *crashLaunch) close() {
	for _, h := range l.handles {
		//unchecked: a duplicate this launch made; nothing to undo
		windows.CloseHandle(h)
	}
	for _, f := range l.owned {
		//unchecked: closing a private file this launch made
		f.Close()
	}
	l.handles, l.owned = nil, nil
}

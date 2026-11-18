package main

import (
	"os"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	"golang.org/x/sys/windows"
)

// heldImageMachineOwned proves that the held file and every folder above it
// can be changed by machine owners alone. Tests replace it.
var heldImageMachineOwned = func(held *os.File, path string) error {
	owners := trustedpath.MachineOwners()
	if err := trustedpath.CheckHandle(windows.Handle(held.Fd()), false, owners); err != nil {
		return err
	}
	return trustedpath.CheckExecutable(path, owners)
}

var procReOpenFile = windows.NewLazySystemDLL("kernel32.dll").NewProc("ReOpenFile")

// shareHeldImageDeletion returns a second hold on the file object strict
// holds that lets another program rename or delete the file, when that file
// and every folder above it can be changed by machine owners alone. There
// nobody else can put another file at the name, so the path and the hold
// keep naming the same object for every caller the hold protects against,
// and Setup can move a running program aside. The new hold still refuses
// writers and carries strict's file key. It returns nil when the folder is
// not proven or the second hold fails; the caller then keeps strict.
func shareHeldImageDeletion(strict *os.File, path, key string) *os.File {
	if heldImageMachineOwned(strict, path) != nil {
		return nil
	}
	return reopenSharingDeletion(strict, path, key)
}

// reopenSharingDeletion returns a second hold on strict's file object that
// lets another program rename or delete the file and still refuses writers,
// or nil when that hold fails or names another object.
func reopenSharingDeletion(strict *os.File, path, key string) *os.File {
	r, _, _ := procReOpenFile.Call(strict.Fd(), uintptr(windows.GENERIC_READ),
		uintptr(windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE), 0)
	if windows.Handle(r) == windows.InvalidHandle || r == 0 {
		return nil
	}
	shared := os.NewFile(r, path)
	if got, err := fileid.FileKeyOf(shared); err != nil || got != key {
		//unchecked: the second hold is dropped; the caller keeps the strict one
		shared.Close()
		return nil
	}
	return shared
}

// shareDeletionAfterStart replaces the hold that kept the file from being
// renamed until a program started from it: the new hold lets an update move
// the running program aside and still refuses writers. Recheck keeps naming
// a moved file as replaced. A failed reopen keeps the strict hold.
func (h *heldApplicationManifest) shareDeletionAfterStart() {
	if h == nil || h.file == nil {
		return
	}
	shared := reopenSharingDeletion(h.file, h.program, h.key)
	if shared == nil {
		return
	}
	strict := h.file
	h.file = shared
	//unchecked: the strict hold is replaced by the shared one on the same object
	strict.Close()
}

package oasetup

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	"golang.org/x/sys/windows"
)

// HeldImageMachineOwned proves that the held file and every folder above it
// can be changed by machine owners alone. Tests replace it.
var HeldImageMachineOwned = func(held *os.File, path string) error {
	owners := trustedpath.MachineOwners()
	if err := trustedpath.CheckHandle(windows.Handle(held.Fd()), false, owners); err != nil {
		return err
	}
	return trustedpath.CheckExecutable(path, owners)
}

var procReOpenFile = windows.NewLazySystemDLL("kernel32.dll").NewProc("ReOpenFile")

// ShareHeldImageDeletion returns a second hold on the file object strict
// holds that lets another program rename or delete the file, when that file
// and every folder above it can be changed by machine owners alone. There
// nobody else can put another file at the name, so the path and the hold
// keep naming the same object for every caller the hold protects against,
// and Setup can move a running program aside. The new hold still refuses
// writers and carries strict's file key. It returns nil when the folder is
// not proven or the second hold fails; the caller then keeps strict.
func ShareHeldImageDeletion(strict *os.File, path, key string) *os.File {
	if HeldImageMachineOwned(strict, path) != nil {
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

// ShareDeletion replaces a hold that keeps the file from being renamed with
// one on the same file object that lets an update move the file aside and
// still refuses writers. The image's own checks have read the path by then.
// Recheck keeps naming a moved file as replaced, and holdStrictly takes the
// strict hold back before the path is used again. A failed reopen keeps the
// strict hold.
func (h *HeldApplicationManifest) ShareDeletion() {
	if h == nil || h.File == nil || h.Shared || h.OwnedShared {
		return
	}
	shared := reopenSharingDeletion(h.File, h.Program, h.Key)
	if shared == nil {
		return
	}
	strict := h.File
	h.File, h.Shared = shared, true
	//unchecked: the strict hold is replaced by the shared one on the same object
	strict.Close()
}

// HoldStrictly takes back the hold that refuses renaming and deletion on the
// held file object, then checks that the path still names it. A caller that
// starts the program by its path calls it first, so the path and the hold
// name the same file through the start. A hold that shares deletion because
// only machine owners can change its folders keeps that hold: nobody else
// can put a file at the name.
func (h *HeldApplicationManifest) HoldStrictly(ctx context.Context) error {
	if h == nil || h.File == nil {
		return errors.New("application manifest: file hold closed")
	}
	if h.Shared {
		r, _, callErr := procReOpenFile.Call(h.File.Fd(), uintptr(windows.GENERIC_READ), uintptr(windows.FILE_SHARE_READ), 0)
		if windows.Handle(r) == windows.InvalidHandle || r == 0 {
			return fmt.Errorf("%w: %v", ErrHeldProgramChanged, callErr)
		}
		strict := os.NewFile(r, h.Program)
		if got, err := fileid.FileKeyOf(strict); err != nil || got != h.Key {
			//unchecked: the reopened hold names another object and is dropped
			strict.Close()
			return errors.Join(fmt.Errorf("%w: another file identity", ErrHeldProgramChanged), err)
		}
		shared := h.File
		h.File, h.Shared = strict, false
		//unchecked: the shared hold is replaced by the strict one on the same object
		shared.Close()
	}
	return h.Recheck(ctx)
}

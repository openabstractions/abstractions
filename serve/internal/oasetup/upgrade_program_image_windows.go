package oasetup

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	"golang.org/x/sys/windows"
)

// The caller holds the containing directory and its ancestors. The returned
// file admits readers but excludes write and delete access until it is closed.
// Only a move or settlement asks for DELETE on this same handle.
func OpenUpgradeProgramImage(folder *os.File, name, scope string, movable bool) (*os.File, UpgradeProgramEntry, error) {
	if scope != "user" && scope != "machine" {
		return nil, UpgradeProgramEntry{}, errors.New("invalid program proof scope")
	}
	if err := fileid.SafeName(name); err != nil {
		return nil, UpgradeProgramEntry{}, err
	}
	access := uint32(windows.FILE_READ_DATA | windows.FILE_READ_ATTRIBUTES)
	if movable {
		access |= windows.DELETE
	}
	if scope == "machine" {
		access |= windows.READ_CONTROL
	}
	path := filepath.Join(folder.Name(), name)
	held, err := OpenUpgradeFile(path, access, windows.FILE_SHARE_READ)
	if err != nil {
		return nil, UpgradeProgramEntry{}, err
	}
	proof, err := ReadUpgradeProgramImage(held, scope)
	if err != nil {
		return nil, UpgradeProgramEntry{}, errors.Join(err, held.Close())
	}
	return held, proof, nil
}

func ReadUpgradeProgramImage(held *os.File, scope string) (UpgradeProgramEntry, error) {
	if scope == "machine" {
		if err := checkMachineUpgradeImage(held); err != nil {
			return UpgradeProgramEntry{}, err
		}
	}
	before, err := held.Stat()
	if err != nil || before.Size() <= 0 {
		return UpgradeProgramEntry{}, errors.Join(err, errors.New("program content is unavailable"))
	}
	digest := sha256.New()
	if _, err := io.CopyN(digest, io.NewSectionReader(held, 0, before.Size()), before.Size()); err != nil {
		return UpgradeProgramEntry{}, err
	}
	after, err := held.Stat()
	if err != nil || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return UpgradeProgramEntry{}, errors.Join(err, errors.New("program content changed during verification"))
	}
	key, err := fileid.FileKeyOf(held)
	if err != nil {
		return UpgradeProgramEntry{}, err
	}
	return UpgradeProgramEntry{Key: key, Digest: "sha256:" + hex.EncodeToString(digest.Sum(nil))}, nil
}

func checkMachineUpgradeImage(held *os.File) error {
	owners := trustedpath.MachineOwners()
	if err := trustedpath.CheckHandle(windows.Handle(held.Fd()), false, owners); err != nil {
		return err
	}
	return trustedpath.CheckExecutable(held.Name(), owners)
}

// checkMachineUpgradeTools proves, through a handle to the held tools folder,
// that the machine owners own it, that only they may add, delete or rename
// what it holds, and that the folders above it pass the same owner rule. It
// needs no program inside, so an update can repair a folder whose programs a
// power cut left aside.
func checkMachineUpgradeTools(tools *os.File) error {
	path, err := windows.UTF16PtrFromString(tools.Name())
	if err != nil {
		return err
	}
	handle, err := windows.CreateFile(path, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return errors.New("the machine-wide tools folder could not be verified")
	}
	folder := os.NewFile(uintptr(handle), tools.Name())
	defer folder.Close()
	held, heldErr := fileid.FileKeyOf(tools)
	opened, openedErr := fileid.FileKeyOf(folder)
	if heldErr != nil || openedErr != nil || held != opened {
		return errors.New("the machine-wide tools folder could not be verified")
	}
	if err := trustedpath.CheckExecutableFolderHandle(handle, trustedpath.MachineOwners()); err != nil {
		return fmt.Errorf("the machine-wide tools folder could not be verified: %w", err)
	}
	return nil
}

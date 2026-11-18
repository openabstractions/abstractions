package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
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
func openUpgradeProgramImage(folder *os.File, name, scope string, movable bool) (*os.File, upgradeProgramEntry, error) {
	if scope != "user" && scope != "machine" {
		return nil, upgradeProgramEntry{}, errors.New("invalid program proof scope")
	}
	if err := fileid.SafeName(name); err != nil {
		return nil, upgradeProgramEntry{}, err
	}
	access := uint32(windows.FILE_READ_DATA | windows.FILE_READ_ATTRIBUTES)
	if movable {
		access |= windows.DELETE
	}
	if scope == "machine" {
		access |= windows.READ_CONTROL
	}
	path := filepath.Join(folder.Name(), name)
	held, err := openUpgradeFile(path, access, windows.FILE_SHARE_READ)
	if err != nil {
		return nil, upgradeProgramEntry{}, err
	}
	proof, err := readUpgradeProgramImage(held, scope)
	if err != nil {
		return nil, upgradeProgramEntry{}, errors.Join(err, held.Close())
	}
	return held, proof, nil
}

func readUpgradeProgramImage(held *os.File, scope string) (upgradeProgramEntry, error) {
	if scope == "machine" {
		if err := checkMachineUpgradeImage(held); err != nil {
			return upgradeProgramEntry{}, err
		}
	}
	before, err := held.Stat()
	if err != nil || before.Size() <= 0 {
		return upgradeProgramEntry{}, errors.Join(err, errors.New("program content is unavailable"))
	}
	digest := sha256.New()
	if _, err := io.CopyN(digest, io.NewSectionReader(held, 0, before.Size()), before.Size()); err != nil {
		return upgradeProgramEntry{}, err
	}
	after, err := held.Stat()
	if err != nil || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return upgradeProgramEntry{}, errors.Join(err, errors.New("program content changed during verification"))
	}
	key, err := fileid.FileKeyOf(held)
	if err != nil {
		return upgradeProgramEntry{}, err
	}
	return upgradeProgramEntry{Key: key, Digest: "sha256:" + hex.EncodeToString(digest.Sum(nil))}, nil
}

func checkMachineUpgradeImage(held *os.File) error {
	owners := trustedpath.MachineOwners()
	if err := trustedpath.CheckHandle(windows.Handle(held.Fd()), false, owners); err != nil {
		return err
	}
	return trustedpath.CheckExecutable(held.Name(), owners)
}

func checkMachineUpgradeTools(tools *os.File) error {
	const access = windows.FILE_READ_ATTRIBUTES | windows.READ_CONTROL
	console, err := openUpgradeFile(filepath.Join(tools.Name(), upgradeConsoleProgram), access, windows.FILE_SHARE_READ)
	if err != nil {
		return errors.New("the machine-wide tools folder could not be verified")
	}
	if err := errors.Join(checkMachineUpgradeImage(console), console.Close()); err != nil {
		return errors.New("the machine-wide tools folder could not be verified")
	}
	return nil
}

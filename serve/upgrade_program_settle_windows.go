package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

// errUpgradeProgramsInUse reports a committed record whose earlier programs
// still run. Their removal waits for a restart or the next update.
var errUpgradeProgramsInUse = errors.New("earlier core programs are still running; their removal waits")

// upgradeProgramsWaiting is errUpgradeProgramsInUse with the leftover paths
// and the reasons they wait.
type upgradeProgramsWaiting struct {
	paths []string
	notes []string
}

func (w *upgradeProgramsWaiting) Error() string        { return errUpgradeProgramsInUse.Error() }
func (w *upgradeProgramsWaiting) Is(target error) bool { return target == errUpgradeProgramsInUse }

// The scope owner has already authenticated the current installer, or proved
// both earlier processes ended under the same lock. A record without its
// exact original directories can never authorize settlement or cleanup.
func settleUpgradeProgramAside(tools *os.File, proof *upgradeProgramProof, ledger upgradeProgramLedger, rollback bool, admit func() error) error {
	if rollback && proof.Committed {
		return errors.New("a committed program record cannot be rolled back")
	}
	root, aside, err := holdUpgradeProgramAside(tools, proof.Record, ledger.scope, false, admit)
	if err != nil {
		return err
	}
	defer func() {
		if aside != nil {
			_ = aside.Close()
		}
		if root != nil {
			_ = root.Close()
		}
	}()
	keys, err := upgradeProgramDirectoryKeys(tools, root, aside)
	if err != nil {
		return err
	}
	if !proof.hasDirectories(keys) {
		return errors.New("program settlement directories changed")
	}
	if !rollback && !proof.Committed {
		committed := *proof
		committed.Committed = true
		if err := admit(); err != nil {
			return err
		}
		if err := ledger.store(&committed); err != nil {
			return err
		}
		proof = &committed
	}
	var incomplete error
	waiting := &upgradeProgramsWaiting{}
	for _, name := range upgradeProcessNames {
		entry, found := proof.Programs[name]
		if !found {
			continue
		}
		err := settleUpgradeProgramEntry(tools, aside, name, ledger.scope, entry, rollback, admit)
		var later *upgradeProgramLater
		if proof.Committed && errors.As(err, &later) {
			waiting.paths = append(waiting.paths, later.path)
			waiting.notes = append(waiting.notes, later.note)
			continue
		}
		if err != nil {
			incomplete = errors.Join(incomplete, fmt.Errorf("%s could not be settled from its exact record", name))
		}
	}
	if incomplete != nil {
		return incomplete
	}
	if len(waiting.paths) != 0 {
		return waiting
	}
	closeErr := aside.Close()
	aside = nil
	if closeErr != nil {
		return closeErr
	}
	removed, err := removeEmptyUpgradeProgramFolder(root, proof.Record, proof.Aside, ledger.scope, admit)
	if err != nil {
		return err
	}
	if !removed {
		return errors.New("the recorded program staging folder is not empty")
	}
	path, err := ledger.proofPath(proof.Record)
	if err != nil {
		return err
	}
	if err := admit(); err != nil {
		return err
	}
	if err := ledger.env.remove(path); err != nil {
		return err
	}
	closeErr = root.Close()
	root = nil
	if closeErr != nil {
		return closeErr
	}
	_, err = removeEmptyUpgradeProgramFolder(tools, upgradeProgramAsideFolder, proof.Root, ledger.scope, admit)
	return err
}

func settleUpgradeProgramEntry(tools, aside *os.File, name, scope string, expected upgradeProgramEntry, rollback bool, admit func() error) (err error) {
	source, old, err := openUpgradeProgramImage(aside, name, scope, true)
	if !rollback && leftoverInUse(err) {
		return laterUpgradeProgram(scope, filepath.Join(aside.Name(), name), err)
	}
	if errors.Is(err, fs.ErrNotExist) {
		if !rollback {
			// With the commit marker durable, an absent file needs no action.
			return nil
		}
		installed, current, err := openUpgradeProgramImage(tools, name, scope, false)
		if err != nil {
			return err
		}
		if current != expected {
			return errors.Join(errors.New("the original program is not at its installed name"), installed.Close())
		}
		return installed.Close()
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, source.Close()) }()
	if old != expected {
		return errors.New("the aside program does not match its saved proof")
	}
	if rollback {
		if err := admit(); err != nil {
			return err
		}
		return renameUpgradeLibrary(source, tools, name, false)
	}
	installed, _, err := openUpgradeProgramImage(tools, name, scope, false)
	if errors.Is(err, fs.ErrNotExist) {
		if err := admit(); err != nil {
			return err
		}
		return renameUpgradeLibrary(source, tools, name, false)
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, installed.Close()) }()
	if err := admit(); err != nil {
		return err
	}
	err = deleteUpgradeFile(source)
	if leftoverInUse(err) {
		return laterUpgradeProgram(scope, filepath.Join(aside.Name(), name), err)
	}
	return err
}

func removeEmptyUpgradeProgramFolder(parent *os.File, name, key, scope string, admit func() error) (bool, error) {
	held, err := openUpgradeProgramFolder(parent, name, scope, windows.FILE_OPEN, true)
	if err != nil {
		return false, err
	}
	current, err := fileid.FileKeyOf(held)
	if err != nil || current != key {
		return false, errors.Join(err, errors.New("program cleanup folder changed"), held.Close())
	}
	if err := admit(); err != nil {
		return false, errors.Join(err, held.Close())
	}
	err = upgradeProgramNativeError(deleteUpgradeFile(held))
	if errors.Is(err, windows.ERROR_DIR_NOT_EMPTY) {
		return false, held.Close()
	}
	return err == nil, errors.Join(err, held.Close())
}

// leftoverInUse reports an earlier program that a process still runs or holds
// without delete sharing. After the commit mark its removal waits.
func leftoverInUse(err error) bool {
	return errors.Is(err, windows.STATUS_CANNOT_DELETE) || errors.Is(err, windows.STATUS_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_ACCESS_DENIED)
}

// upgradeProgramLater reports an earlier program whose removal waits.
type upgradeProgramLater struct{ path, note string }

func (l *upgradeProgramLater) Error() string { return l.note }

func laterUpgradeProgram(_ string, path string, cause error) error {
	return &upgradeProgramLater{path: path, note: fmt.Sprintf("earlier program %s is still in use (%v)", path, cause)}
}

// waitForUpgradeLeftovers logs each leftover once and, in machine scope,
// schedules its removal at the next restart. The next update also removes it.
// waitForUpgradeLeftoversHook observes the final waiting path in tests.
var waitForUpgradeLeftoversHook = func([]string) {}

func waitForUpgradeLeftovers(scope string, waiting *upgradeProgramsWaiting) {
	waitForUpgradeLeftoversHook(waiting.paths)
	for i, path := range waiting.paths {
		note := waiting.notes[i] + "; the next update retries its removal"
		if scope == "machine" {
			if err := removeUpgradeLibraryAtRestart(path); err != nil {
				note += fmt.Sprintf(" (restart removal: %v)", err)
			} else {
				note += " and removal waits for the next restart"
			}
		}
		noteUpgradeLibraryLater(scope, note)
	}
}

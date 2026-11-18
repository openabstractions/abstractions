package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

// Used only while the caller owns the existing scope lock. The exclusion,
// original or joined installer, live caller and folder set must still be the
// same before an effect can use the held files.
func checkCurrentUpgradeProgramOwner(ctx context.Context, ledger upgradeProgramLedger, expected *upgradeExclusion,
	caller processIdentity, rollback bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if caller.Created <= 0 {
		return errors.New("the installer occurrence could not be verified")
	}
	current, path, err := ledger.env.load(ledger.scope)
	if err != nil || current == nil || path != ledger.path || current.Installer != expected.Installer ||
		!current.Begun.Equal(expected.Begun) || !slices.Equal(current.Folders, expected.Folders) {
		return errors.New("the program update exclusion changed")
	}
	admitted, err := ledger.env.admittedUpgradeInstaller(path, current)
	if err != nil || ledger.env.proveLive == nil || !ledger.env.proveLive(caller) ||
		!sameUpgradeInstaller(admitted, caller) && !ledger.env.canRollbackJoinedUpgrade(current, admitted, caller, rollback) {
		return errors.New("the program update no longer has the same installer")
	}
	return nil
}

// V2 file changes need an exact live occurrence. Legacy activation may still
// use its grace period when a process cannot be queried.
func proveUpgradeInstallerLive(installer processIdentity, ops upgradeCensusOps) bool {
	if installer.PID == 0 || installer.Created <= 0 {
		return false
	}
	process, err := ops.open(installer.PID, windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE)
	if err != nil {
		return false
	}
	created, birthErr := ops.created(process)
	ended, waitErr := ops.exited(process)
	return errors.Join(birthErr, waitErr, ops.close(process)) == nil && created == installer.Created && !ended
}

// Only the same held tools folder is eligible for recovery or for new moves.
// An earlier folder without a readable exact record remains owned by no
// current operation and stays in place.
func recoverEarlierUpgradePrograms(tools *os.File, active string, ledger upgradeProgramLedger, current func() error) []string {
	root, err := openUpgradeProgramFolder(tools, upgradeProgramAsideFolder, ledger.scope, windows.FILE_OPEN, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return []string{"earlier core program files could not be checked"}
	}
	entries, err := root.ReadDir(-1)
	if err = errors.Join(err, root.Close()); err != nil {
		return []string{"earlier core program files could not be checked"}
	}
	var notes []string
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || name == active || !validUpgradeAsideRecord(name) {
			continue
		}
		if err := current(); err != nil {
			return append(notes, err.Error())
		}
		proof, err := ledger.load(name)
		if err != nil || proof == nil || !earlierUpgradeProgramOwnersEnded(ledger.env, proof) {
			continue
		}
		admit := func() error {
			if err := current(); err != nil {
				return err
			}
			if !earlierUpgradeProgramOwnersEnded(ledger.env, proof) {
				return errors.New("an earlier program update owner is not proved ended")
			}
			return nil
		}
		if err := settleUpgradeProgramAside(tools, proof, ledger, !proof.Committed, admit); err != nil {
			notes = append(notes, "earlier core program files remain in their exact recorded locations")
		}
	}
	return notes
}

func earlierUpgradeProgramOwnersEnded(env exclusionEnv, proof *upgradeProgramProof) bool {
	return env.ended != nil && proof.Installer.Created > 0 && proof.Mover.Created > 0 &&
		env.ended(proof.Installer) && (proof.Mover == proof.Installer || env.ended(proof.Mover))
}

func moveOwnedUpgradePrograms(ctx context.Context, tools *os.File, record *upgradeExclusion, mover processIdentity,
	ledger upgradeProgramLedger, earlier upgradeProgramOrigins) []string {
	current := func() error { return checkCurrentUpgradeProgramOwner(ctx, ledger, record, mover, false) }
	if err := current(); err != nil {
		return []string{err.Error()}
	}
	notes := recoverEarlierUpgradePrograms(tools, upgradeAsideName(record), ledger, current)
	for _, name := range upgradeProcessNames {
		if len(earlier[name]) == 0 {
			continue
		}
		if err := stageUpgradeProgram(tools, name, record, mover, ledger, earlier, current); err != nil {
			notes = append(notes, fmt.Sprintf("%s stayed in place because program custody could not be established: %s",
				name, boundedUpgradeCause(err)))
		}
	}
	return notes
}

func settleCurrentUpgradePrograms(ctx context.Context, record *upgradeExclusion, caller processIdentity,
	ledger upgradeProgramLedger, rollback bool) error {
	current := func() error { return checkCurrentUpgradeProgramOwner(ctx, ledger, record, caller, rollback) }
	name := upgradeAsideName(record)
	proof, err := ledger.load(name)
	if err != nil {
		return errors.New("the current staged program record could not be verified")
	}
	if proof != nil {
		if err := current(); err != nil {
			return err
		}
		// Burn may hold the exclusion while its joined MSI made each move.
		// Its admitted fallback must settle that same mover's exact record.
		mover, err := ledger.env.admittedUpgradeInstaller(ledger.path, record)
		if err != nil || proof.Installer != record.Installer || proof.Mover != mover || !proof.Begun.Equal(record.Begun) {
			return errors.New("the staged program record belongs to a different upgrade")
		}
	}
	wanted := ""
	if proof != nil {
		wanted = proof.Tools
	}
	tools, release, err := holdCurrentProgramTools(record, name, ledger.scope, wanted)
	if err != nil || proof == nil {
		return err
	}
	defer release()
	err = settleUpgradeProgramAside(tools, proof, ledger, rollback, current)
	if errors.Is(err, errUpgradeProgramsInUse) {
		// Our own moved programs still run: stop them within half the time
		// left, then try again to remove the leftovers.
		if stopCtx, cancel, ok := halfUpgradeBudget(ctx); ok {
			stopMovedUpgradePrograms(stopCtx, record.Folders, ledger.scope)
			_, bounded := stopCtx.Deadline()
			for attempt := 0; errors.Is(err, errUpgradeProgramsInUse) && stopCtx.Err() == nil && (bounded || attempt == 0); attempt++ {
				again, loadErr := ledger.load(name)
				if loadErr != nil || again == nil {
					break
				}
				proof = again
				if err = settleUpgradeProgramAside(tools, proof, ledger, rollback, current); errors.Is(err, errUpgradeProgramsInUse) {
					// Windows releases an ended process's image a moment after its exit.
					select {
					case <-stopCtx.Done():
					case <-time.After(upgradeWait(stopCtx, 200*time.Millisecond)):
					}
				}
			}
			cancel()
		}
		if err == nil {
			return checkSettledUpgradeProgramHomes(record, ledger)
		}
	}
	var waiting *upgradeProgramsWaiting
	if errors.As(err, &waiting) {
		// The committed record stays for the next update to settle; the
		// incoming programs must already stand at their installed names.
		waitForUpgradeLeftovers(ledger.scope, waiting)
		return checkIncomingUpgradePrograms(tools, proof, ledger.scope)
	}
	if err != nil {
		return err
	}
	return checkSettledUpgradeProgramHomes(record, ledger)
}

func holdCurrentProgramTools(record *upgradeExclusion, name, scope, wanted string) (_ *os.File, _ func(), err error) {
	var matched *os.File
	var releaseMatched func()
	defer func() {
		if err != nil && releaseMatched != nil {
			releaseMatched()
		}
	}()
	for _, folder := range record.Folders {
		tools, release, err := holdUpgradeDirectory(filepath.Join(folder, "tools"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, nil, errors.New("an update tools folder could not be verified")
		}
		if wanted != "" {
			key, err := fileid.FileKeyOf(tools)
			if err != nil || key == wanted && matched != nil {
				release()
				return nil, nil, errors.New("the original program tools folder is ambiguous or has no identity proof")
			}
			if key == wanted {
				matched, releaseMatched = tools, release
				continue
			}
		}
		err = refuseUnrecordedCurrentProgramAside(tools, name, scope)
		release()
		if err != nil {
			return nil, nil, err
		}
	}
	if wanted != "" && matched == nil {
		return nil, nil, errors.New("the original program tools folder could not be found")
	}
	return matched, releaseMatched, nil
}

func checkSettledUpgradeProgramHomes(record *upgradeExclusion, ledger upgradeProgramLedger) error {
	name := upgradeAsideName(record)
	proof, err := ledger.load(name)
	if err != nil || proof != nil {
		return errors.New("the current staged program record is still unsettled")
	}
	_, _, err = holdCurrentProgramTools(record, name, ledger.scope, "")
	return err
}

func refuseUnrecordedCurrentProgramAside(tools *os.File, name, scope string) error {
	root, aside, err := holdUpgradeProgramAside(tools, name, scope, false, nil)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err == nil {
		_ = aside.Close()
		_ = root.Close()
	}
	return errors.New("a current program aside folder has no verified record")
}

// boundedUpgradeCause keeps a refusal's cause on one short log line.
func boundedUpgradeCause(err error) string {
	cause := strings.Join(strings.Fields(err.Error()), " ")
	if runes := []rune(cause); len(runes) > 300 {
		cause = string(runes[:300]) + "..."
	}
	return cause
}

// checkIncomingUpgradePrograms proves each program the record moved aside has
// a different file at its installed name.
func checkIncomingUpgradePrograms(tools *os.File, proof *upgradeProgramProof, scope string) error {
	for name, moved := range proof.Programs {
		installed, current, err := openUpgradeProgramImage(tools, name, scope, false)
		if err != nil {
			return fmt.Errorf("the incoming %s is not at its installed name: %w", name, err)
		}
		err = installed.Close()
		if current.Key == moved.Key {
			return fmt.Errorf("the incoming %s is not at its installed name", name)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// halfUpgradeBudget gives half the time left on ctx; ok is false when none is left.
func halfUpgradeBudget(ctx context.Context) (context.Context, context.CancelFunc, bool) {
	deadline, has := ctx.Deadline()
	if !has {
		stop, cancel := context.WithCancel(ctx)
		return stop, cancel, ctx.Err() == nil
	}
	left := time.Until(deadline)
	if left <= 0 {
		return nil, nil, false
	}
	stop, cancel := context.WithTimeout(ctx, left/2)
	return stop, cancel, true
}

// movedStoppablePrograms are the moved programs a finish may end: the
// runtime, the supervisor and the Presenter. A moved chat helper or Panel
// keeps running and its removal waits.
var movedStoppablePrograms = []string{windowlessName, upgradeConsoleProgram, presenterImage}

// stopMovedUpgradePrograms asks each moved runtime, supervisor and Presenter
// to close, waits once for all, then ends those left. A process it cannot stop
// leaves one log line; the update still finishes.
var stopMovedUpgradePrograms = func(ctx context.Context, folders []string, scope string) {
	ops := systemUpgradeCensusOps()
	ops.classify = movedUpgradeImage
	processes, err := censusUpgradeProcessesContext(ctx, folders, ops, nil)
	if err != nil {
		noteUpgradeLibraryLater(scope, "earlier programs moved aside could not be listed: "+boundedUpgradeCause(err))
	}
	for _, process := range processes {
		_ = process.requestClose()
	}
	// A windowless program never sees the close request: the close wait is
	// short and the rest of the budget stays for the removal.
	closeWait := upgradeCloseWait
	if deadline, ok := ctx.Deadline(); ok {
		closeWait = min(closeWait, time.Until(deadline)/4)
	}
	closeWait = upgradeWait(ctx, closeWait)
	closeBy := time.Now().Add(closeWait)
	var failure error
	for _, process := range processes {
		exited, err := process.wait(upgradeWait(ctx, max(0, time.Until(closeBy))))
		if err == nil && !exited {
			if err = process.terminate(); err == nil {
				_, err = process.wait(upgradeWait(ctx, upgradeExitWait))
			}
		}
		failure = errors.Join(failure, err, process.close())
	}
	if failure != nil {
		noteUpgradeLibraryLater(scope, "earlier programs moved aside could not all be stopped: "+boundedUpgradeCause(failure))
	}
}

package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func testUpgradeProgramAside(t *testing.T) (*os.File, *oasetup.UpgradeExclusion, oasetup.UpgradeProgramLedger) {
	t.Helper()
	return testUpgradeProgramAsideIn(t, t.TempDir())
}

func testUpgradeProgramAsideIn(t *testing.T, folder string) (*os.File, *oasetup.UpgradeExclusion, oasetup.UpgradeProgramLedger) {
	t.Helper()
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	tools, release, err := oasetup.HoldUpgradeDirectory(folder)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	x := newUpgradeLibraryExclusion(t)
	path, unlock, err := x.env.LockScope(t.Context(), "user")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unlock)
	return tools, &oasetup.UpgradeExclusion{Installer: holderFor(41), Begun: x.env.Now()},
		oasetup.UpgradeProgramLedger{Env: x.env, Scope: "user", Path: path}
}

func testAdmitUpgradeProgram() error { return nil }

func TestStageUpgradeProgramSavesProofBeforeMovingAndKeepsOccupiedName(t *testing.T) {
	tools, record, ledger := testUpgradeProgramAside(t)
	mover := holderFor(42)
	const console, supervisor = "openabstractions.exe", "openabstractionsw.exe"
	const oldConsole, oldSupervisor = "earlier console", "earlier supervisor"
	consoleDigest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(oldConsole)))
	supervisorDigest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(oldSupervisor)))
	origins := oasetup.UpgradeProgramOrigins{console: {consoleDigest: {}}, supervisor: {supervisorDigest: {}}}
	installed := filepath.Join(tools.Name(), console)
	writeAsideFile(t, installed, oldConsole)
	if err := oasetup.StageUpgradeProgram(tools, console, record, mover, ledger, origins, testAdmitUpgradeProgram); err != nil {
		t.Fatal(err)
	}
	nameOfRecord := oasetup.UpgradeAsideName(record)
	proof, err := ledger.Load(nameOfRecord)
	if err != nil || proof == nil || proof.Programs[console].Digest != consoleDigest {
		t.Fatalf("program move did not retain the exact proof: %+v, %v", proof, err)
	}
	aside := filepath.Join(tools.Name(), oasetup.UpgradeProgramAsideFolder, nameOfRecord)
	if _, err := os.Stat(installed); !errors.Is(err, os.ErrNotExist) || readAsideFile(t, filepath.Join(aside, console)) != oldConsole {
		t.Fatalf("the exact program was not moved to the free name: %v", err)
	}
	writeAsideFile(t, filepath.Join(tools.Name(), supervisor), oldSupervisor)
	writeAsideFile(t, filepath.Join(aside, supervisor), "occupied")
	if err := oasetup.StageUpgradeProgram(tools, supervisor, record, mover, ledger, origins, testAdmitUpgradeProgram); err == nil {
		t.Fatal("moved over an existing entry")
	}
	proof, err = ledger.Load(nameOfRecord)
	if err != nil || proof == nil || proof.Programs[supervisor].Digest != supervisorDigest {
		t.Fatalf("attempted move did not retain its exact intent: %+v, %v", proof, err)
	}
	if readAsideFile(t, filepath.Join(aside, supervisor)) != "occupied" ||
		readAsideFile(t, filepath.Join(tools.Name(), supervisor)) != oldSupervisor {
		t.Fatal("a refused move changed one of the files")
	}
}

func TestStageUpgradeProgramLeavesFilesInPlaceWhenOriginOrSaveIsUnavailable(t *testing.T) {
	tools, record, ledger := testUpgradeProgramAside(t)
	mover := holderFor(42)
	const name, body = "openabstractions.exe", "earlier console"
	installed := filepath.Join(tools.Name(), name)
	writeAsideFile(t, installed, body)
	if err := oasetup.StageUpgradeProgram(tools, name, record, mover, ledger, nil, testAdmitUpgradeProgram); err == nil {
		t.Fatal("moved without earlier package origin")
	}
	root := filepath.Join(tools.Name(), oasetup.UpgradeProgramAsideFolder)
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unproved program created an aside folder: %v", err)
	}
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body)))
	origins := oasetup.UpgradeProgramOrigins{name: {digest: {}}}
	save := ledger.Env.WriteContext
	refused := errors.New("fixture save refused")
	ledger.Env.WriteContext = func(context.Context, string, string, []byte) error { return refused }
	if err := oasetup.StageUpgradeProgram(tools, name, record, mover, ledger, origins, testAdmitUpgradeProgram); !errors.Is(err, refused) {
		t.Fatalf("move ignored failed proof save: %v", err)
	}
	ledger.Env.WriteContext = save
	if err := oasetup.StageUpgradeProgram(tools, name, record, mover, ledger, origins, testAdmitUpgradeProgram); err == nil {
		t.Fatal("claimed an existing aside folder without its proof")
	}
	if readAsideFile(t, installed) != body {
		t.Fatal("a refused move changed the installed copy")
	}
	if _, err := os.Stat(filepath.Join(root, oasetup.UpgradeAsideName(record), name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused move has a program in the aside folder: %v", err)
	}
}

func TestSettleUpgradeProgramCommitsBeforeChangingFiles(t *testing.T) {
	tools, record, ledger := testUpgradeProgramAside(t)
	const console, supervisor = "openabstractions.exe", "openabstractionsw.exe"
	const oldConsole, oldSupervisor = "earlier console", "earlier supervisor"
	consoleDigest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(oldConsole)))
	supervisorDigest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(oldSupervisor)))
	origins := oasetup.UpgradeProgramOrigins{console: {consoleDigest: {}}, supervisor: {supervisorDigest: {}}}
	mover := holderFor(42)
	installedConsole := filepath.Join(tools.Name(), console)
	installedSupervisor := filepath.Join(tools.Name(), supervisor)
	writeAsideFile(t, installedConsole, oldConsole)
	writeAsideFile(t, installedSupervisor, oldSupervisor)
	for _, name := range []string{console, supervisor} {
		if err := oasetup.StageUpgradeProgram(tools, name, record, mover, ledger, origins, testAdmitUpgradeProgram); err != nil {
			t.Fatal(err)
		}
	}
	writeAsideFile(t, installedConsole, "new console")
	nameOfRecord := oasetup.UpgradeAsideName(record)
	proof, err := ledger.Load(nameOfRecord)
	if err != nil || proof == nil || proof.Committed {
		t.Fatalf("expected the uncommitted program record: %+v, %v", proof, err)
	}
	root := filepath.Join(tools.Name(), oasetup.UpgradeProgramAsideFolder)
	aside := filepath.Join(root, nameOfRecord)
	save := ledger.Env.WriteContext
	refused := errors.New("commit marker save refused")
	ledger.Env.WriteContext = func(_ context.Context, _, scope string, data []byte) error {
		pending, err := oasetup.DecodeUpgradeProgramProof(data, scope, nameOfRecord)
		if err != nil || pending == nil || !pending.Committed {
			t.Fatalf("did not save the committed occurrence first: %+v, %v", pending, err)
		}
		return refused
	}
	if err := oasetup.SettleUpgradeProgramAside(tools, proof, ledger, false, testAdmitUpgradeProgram); !errors.Is(err, refused) {
		t.Fatalf("commit ignored failed save: %v", err)
	}
	if readAsideFile(t, filepath.Join(aside, console)) != oldConsole ||
		readAsideFile(t, filepath.Join(aside, supervisor)) != oldSupervisor {
		t.Fatal("an intent save failure changed an aside file")
	}
	ledger.Env.WriteContext = save
	if err := oasetup.SettleUpgradeProgramAside(tools, proof, ledger, false, testAdmitUpgradeProgram); err != nil {
		t.Fatal(err)
	}
	if readAsideFile(t, installedConsole) != "new console" || readAsideFile(t, installedSupervisor) != oldSupervisor {
		t.Fatal("settlement replaced an occupied name or did not return to a free name")
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the exact empty v2 folders were not removed: %v", err)
	}
	if got, err := ledger.Load(nameOfRecord); got != nil || err != nil {
		t.Fatalf("the completed proof was not retired: %+v, %v", got, err)
	}
}

func TestSettleUpgradeProgramRollbackKeepsBothAtAnOccupiedName(t *testing.T) {
	tools, record, ledger := testUpgradeProgramAside(t)
	const name, body = "openabstractions.exe", "earlier console"
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body)))
	installed := filepath.Join(tools.Name(), name)
	writeAsideFile(t, installed, body)
	origins := oasetup.UpgradeProgramOrigins{name: {digest: {}}}
	if err := oasetup.StageUpgradeProgram(tools, name, record, holderFor(42), ledger, origins, testAdmitUpgradeProgram); err != nil {
		t.Fatal(err)
	}
	nameOfRecord := oasetup.UpgradeAsideName(record)
	proof, err := ledger.Load(nameOfRecord)
	if err != nil || proof == nil {
		t.Fatalf("expected the program record: %+v, %v", proof, err)
	}
	writeAsideFile(t, installed, "occupied")
	if err := oasetup.SettleUpgradeProgramAside(tools, proof, ledger, true, testAdmitUpgradeProgram); err == nil {
		t.Fatal("an occupied program name was reported restored")
	}
	aside := filepath.Join(tools.Name(), oasetup.UpgradeProgramAsideFolder, nameOfRecord, name)
	if readAsideFile(t, aside) != body || readAsideFile(t, installed) != "occupied" {
		t.Fatal("rollback changed an occupied name or discarded the earlier program")
	}
	if got, err := ledger.Load(nameOfRecord); err != nil || got == nil || got.Committed {
		t.Fatalf("incomplete rollback changed the program record: %+v, %v", got, err)
	}
}

func TestStageUpgradeProgramRechecksTheOwnerAfterSavingIntent(t *testing.T) {
	tools, record, ledger := testUpgradeProgramAside(t)
	const name, body = "openabstractions.exe", "earlier console"
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body)))
	origins := oasetup.UpgradeProgramOrigins{name: {digest: {}}}
	installed := filepath.Join(tools.Name(), name)
	writeAsideFile(t, installed, body)
	departed := errors.New("fixture installer ended")
	var saved bool
	admit := func() error {
		if saved {
			return departed
		}
		return nil
	}
	save := ledger.Env.WriteContext
	ledger.Env.WriteContext = func(ctx context.Context, path, scope string, data []byte) error {
		err := save(ctx, path, scope, data)
		saved = err == nil
		return err
	}
	if err := oasetup.StageUpgradeProgram(tools, name, record, holderFor(42), ledger, origins, admit); !errors.Is(err, departed) {
		t.Fatalf("program move did not recheck the lost installer occurrence: %v", err)
	}
	nameOfRecord := oasetup.UpgradeAsideName(record)
	proof, err := ledger.Load(nameOfRecord)
	if err != nil || proof == nil || proof.Programs[name].Digest != digest {
		t.Fatalf("the durable intent was lost: %+v, %v", proof, err)
	}
	aside := filepath.Join(tools.Name(), oasetup.UpgradeProgramAsideFolder, nameOfRecord, name)
	if _, err := os.Stat(aside); !errors.Is(err, os.ErrNotExist) || readAsideFile(t, installed) != body {
		t.Fatalf("program moved after the proved installer ended: %v", err)
	}
}

func TestRecoverEarlierUpgradeProgramsRequiresBothProcessOccurrencesToHaveEnded(t *testing.T) {
	tools, record, ledger := testUpgradeProgramAside(t)
	mover := holderFor(42)
	const name, body = "openabstractions.exe", "earlier console"
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body)))
	origins := oasetup.UpgradeProgramOrigins{name: {digest: {}}}
	installed := filepath.Join(tools.Name(), name)
	writeAsideFile(t, installed, body)
	if err := oasetup.StageUpgradeProgram(tools, name, record, mover, ledger, origins, testAdmitUpgradeProgram); err != nil {
		t.Fatal(err)
	}
	nameOfRecord := oasetup.UpgradeAsideName(record)
	root := filepath.Join(tools.Name(), oasetup.UpgradeProgramAsideFolder)
	aside := filepath.Join(root, nameOfRecord, name)
	unknown := filepath.Join(root, "88-1", name)
	writeAsideFile(t, unknown, "folder without a proof")
	ended := map[oasetup.ProcessIdentity]bool{record.Installer: true}
	ledger.Env.Ended = func(id oasetup.ProcessIdentity) bool { return ended[id] }
	if notes := oasetup.RecoverEarlierUpgradePrograms(tools, "99-1", ledger, testAdmitUpgradeProgram); len(notes) != 0 {
		t.Fatalf("read earlier upgrade isolation: %q", notes)
	}
	if _, err := os.Stat(installed); !errors.Is(err, os.ErrNotExist) || readAsideFile(t, aside) != body {
		t.Fatalf("a mover still running did not keep its file aside: %v", err)
	}
	ended[mover] = true
	if notes := oasetup.RecoverEarlierUpgradePrograms(tools, "99-1", ledger, testAdmitUpgradeProgram); len(notes) != 0 {
		t.Fatalf("recover exact earlier program: %q", notes)
	}
	if readAsideFile(t, installed) != body || readAsideFile(t, unknown) != "folder without a proof" {
		t.Fatal("recovery returned other bytes or changed the unproved folder")
	}
	if got, err := ledger.Load(nameOfRecord); got != nil || err != nil {
		t.Fatalf("recovery retained the completed program record: %+v, %v", got, err)
	}
}

func TestUpgradeProgramOwnerRechecksCurrentOccurrenceUnderTheScopeLock(t *testing.T) {
	x := newTestExclusion(t)
	caller := holderFor(41)
	x.alive[caller.PID] = true
	if err := x.env.Begin("user", []string{testFolder}, caller); err != nil {
		t.Fatal(err)
	}
	path, unlock, err := x.env.LockScope(t.Context(), "user")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	current, _, err := x.env.Load("user")
	if err != nil || current == nil {
		t.Fatalf("read the fixture exclusion: %+v, %v", current, err)
	}
	ledger := oasetup.UpgradeProgramLedger{Env: x.env, Scope: "user", Path: path}
	if err := oasetup.CheckCurrentUpgradeProgramOwner(t.Context(), ledger, current, caller, false); err != nil {
		t.Fatal(err)
	}
	changed := *current
	changed.Begun = current.Begun.Add(time.Second)
	if err := oasetup.CheckCurrentUpgradeProgramOwner(t.Context(), ledger, &changed, caller, false); err == nil {
		t.Fatal("an exclusion from another upgrade generation authorized a file effect")
	}
	strict := ledger.Env.ProveLive
	ledger.Env.ProveLive = func(oasetup.ProcessIdentity) bool { return false }
	if !ledger.Env.Alive(caller, current.Begun) {
		t.Fatal("the legacy guard must still consider this fixture active")
	}
	if err := oasetup.CheckCurrentUpgradeProgramOwner(t.Context(), ledger, current, caller, false); err == nil {
		t.Fatal("the legacy grace period authorized a program file effect")
	}
	ledger.Env.ProveLive = strict
	delete(x.alive, caller.PID)
	if err := oasetup.CheckCurrentUpgradeProgramOwner(t.Context(), ledger, current, caller, false); err == nil {
		t.Fatal("an ended installer authorized a file effect")
	}
}

func TestUpgradeProgramInstallerLivenessRequiresExactNativeReadback(t *testing.T) {
	installer := holderFor(41)
	const handle windows.Handle = 122
	unreadable := errors.New("fixture observation unavailable")
	for _, row := range []struct {
		name              string
		birth             int64
		ended             bool
		openErr, birthErr error
		waitErr, closeErr error
		want              bool
	}{
		{name: "exact", birth: installer.Created, want: true},
		{name: "reused", birth: installer.Created + 1},
		{name: "ended", birth: installer.Created, ended: true},
		{name: "open unreadable", openErr: unreadable},
		{name: "birth unreadable", birthErr: unreadable},
		{name: "wait unreadable", birth: installer.Created, waitErr: unreadable},
		{name: "close refused", birth: installer.Created, closeErr: unreadable},
	} {
		t.Run(row.name, func(t *testing.T) {
			closed := false
			ops := oasetup.UpgradeCensusOps{
				Open: func(pid, access uint32) (windows.Handle, error) {
					if pid != installer.PID || access != windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE {
						t.Fatalf("unexpected native process request: %d %#x", pid, access)
					}
					if row.openErr != nil {
						return 0, row.openErr
					}
					return handle, nil
				},
				Created: func(process windows.Handle) (int64, error) {
					if process != handle {
						t.Fatalf("birth read used another handle: %v", process)
					}
					return row.birth, row.birthErr
				},
				Exited: func(process windows.Handle) (bool, error) {
					if process != handle {
						t.Fatalf("wait used another handle: %v", process)
					}
					return row.ended, row.waitErr
				},
				Close: func(process windows.Handle) error {
					if process != handle || closed {
						t.Fatalf("invalid handle close: %v, closed=%v", process, closed)
					}
					closed = true
					return row.closeErr
				},
			}
			if got := oasetup.ProveUpgradeInstallerLive(installer, ops); got != row.want || closed != (row.openErr == nil) {
				t.Fatalf("live=%v, close=%v", got, closed)
			}
		})
	}
}

func TestUpgradeRollbackKeepsTheExclusionWhenTheRecordedProgramFolderStays(t *testing.T) {
	x := newUpgradeLibraryExclusion(t)
	folder := t.TempDir()
	const name, body = "openabstractions.exe", "earlier console"
	installed := filepath.Join(folder, "tools", name)
	writeAsideFile(t, installed, body)
	caller := holderFor(41)
	x.alive[caller.PID] = true
	if err := x.env.Begin("user", []string{folder}, caller); err != nil {
		t.Fatal(err)
	}
	scope, unlock, err := x.env.LockScope(t.Context(), "user")
	if err != nil {
		t.Fatal(err)
	}
	record, _, err := x.env.Load("user")
	if err != nil || record == nil {
		unlock()
		t.Fatalf("read the fixture exclusion: %+v, %v", record, err)
	}
	tools, release, err := oasetup.HoldUpgradeDirectory(filepath.Join(folder, "tools"))
	if err != nil {
		unlock()
		t.Fatal(err)
	}
	ledger := oasetup.UpgradeProgramLedger{Env: x.env, Scope: "user", Path: scope}
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body)))
	notes := oasetup.MoveOwnedUpgradePrograms(t.Context(), tools, record, caller, ledger,
		oasetup.UpgradeProgramOrigins{name: {digest: {}}})
	release()
	unlock()
	if len(notes) != 0 {
		t.Fatalf("stage sole original tools folder: %q", notes)
	}
	nameOfRecord := oasetup.UpgradeAsideName(record)
	foreign := filepath.Join(folder, "tools", oasetup.UpgradeProgramAsideFolder, nameOfRecord, "other.txt")
	writeAsideFile(t, foreign, "unrecorded inert file")
	prepare := func(*oasetup.UpgradeExclusion) error {
		t.Fatal("an incomplete rollback reached start preparation")
		return nil
	}
	if _, _, err := oasetup.SettleUpgradeAsideBeforeRelease(t.Context(), x.env, "user", true, caller, true, nil, prepare); err == nil {
		t.Fatal("rollback reported success with a nonempty recorded folder")
	}
	if saved, _, err := x.env.Load("user"); err != nil || saved == nil || saved.Installer != caller {
		t.Fatalf("incomplete rollback released its exclusion: %+v, %v", saved, err)
	}
	if proof, err := ledger.Load(nameOfRecord); err != nil || proof == nil || proof.Committed {
		t.Fatalf("incomplete rollback changed its retained record: %+v, %v", proof, err)
	}
	if readAsideFile(t, foreign) != "unrecorded inert file" || readAsideFile(t, installed) != body {
		t.Fatal("rollback changed the unrecorded file or lost the known program")
	}
}

func TestSettleCurrentUpgradeProgramsFindsOnlyTheRecordedToolsFolder(t *testing.T) {
	x := newUpgradeLibraryExclusion(t)
	root, other := t.TempDir(), t.TempDir()
	const name, body = "openabstractions.exe", "earlier console"
	installed := filepath.Join(root, "tools", name)
	otherProgram := filepath.Join(other, "tools", name)
	writeAsideFile(t, installed, body)
	writeAsideFile(t, otherProgram, "different admitted exclusion folder")
	caller := holderFor(41)
	x.alive[caller.PID] = true
	if err := x.env.Begin("user", []string{root, other}, caller); err != nil {
		t.Fatal(err)
	}
	scope, unlock, err := x.env.LockScope(t.Context(), "user")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	record, _, err := x.env.Load("user")
	if err != nil || record == nil {
		t.Fatalf("read the fixture exclusion: %+v, %v", record, err)
	}
	tools, release, err := oasetup.HoldUpgradeDirectory(filepath.Join(root, "tools"))
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body)))
	ledger := oasetup.UpgradeProgramLedger{Env: x.env, Scope: "user", Path: scope}
	notes := oasetup.MoveOwnedUpgradePrograms(t.Context(), tools, record, caller, ledger,
		oasetup.UpgradeProgramOrigins{name: {digest: {}}})
	release()
	if len(notes) != 0 {
		t.Fatalf("stage sole original tools folder: %q", notes)
	}
	nameOfRecord := oasetup.UpgradeAsideName(record)
	foreignDir := filepath.Join(other, "tools", oasetup.UpgradeProgramAsideFolder, nameOfRecord)
	foreign := filepath.Join(foreignDir, name)
	writeAsideFile(t, foreign, "unrecorded sibling program")
	if err := oasetup.SettleCurrentUpgradePrograms(t.Context(), record, caller, ledger, true); err == nil {
		t.Fatal("an earlier matching tools home hid the unrecorded sibling state")
	}
	if fileExists(installed) || readAsideFile(t, filepath.Join(root, "tools", oasetup.UpgradeProgramAsideFolder, nameOfRecord, name)) != body ||
		readAsideFile(t, foreign) != "unrecorded sibling program" {
		t.Fatal("settlement changed an exact original or an unrecorded sibling")
	}
	if err := errors.Join(os.Remove(foreign), os.Remove(foreignDir)); err != nil {
		t.Fatal(err)
	}
	if err := oasetup.SettleCurrentUpgradePrograms(t.Context(), record, caller, ledger, true); err != nil {
		t.Fatal(err)
	}
	if readAsideFile(t, installed) != body || readAsideFile(t, otherProgram) != "different admitted exclusion folder" {
		t.Fatal("settlement touched another folder in the exclusion")
	}
	unknown := filepath.Join(root, "tools", oasetup.UpgradeProgramAsideFolder, nameOfRecord, name)
	writeAsideFile(t, unknown, "unknown current program")
	if err := oasetup.SettleCurrentUpgradePrograms(t.Context(), record, caller, ledger, true); err == nil {
		t.Fatal("unproved current program state was reported settled")
	}
	if readAsideFile(t, installed) != body || readAsideFile(t, unknown) != "unknown current program" {
		t.Fatal("unclear program custody changed an installed or unproved copy")
	}
}

// A rollback after a power cut finds the program record of an update whose
// installer ended before it committed: it returns the programs, releases the
// exclusion and starts the restored runtime.
func TestRollbackSettlesAnEndedUpgradeAndStartsTheRestoredRuntime(t *testing.T) {
	x := newUpgradeLibraryExclusion(t)
	folder := t.TempDir()
	const name, body = "openabstractions.exe", "earlier console"
	installed := filepath.Join(folder, "tools", name)
	writeAsideFile(t, installed, body)
	ended := holderFor(41)
	x.alive[ended.PID] = true
	if err := x.env.Begin("user", []string{folder}, ended); err != nil {
		t.Fatal(err)
	}
	scope, unlock, err := x.env.LockScope(t.Context(), "user")
	if err != nil {
		t.Fatal(err)
	}
	record, _, err := x.env.Load("user")
	if err != nil || record == nil {
		unlock()
		t.Fatalf("read the fixture exclusion: %+v, %v", record, err)
	}
	tools, release, err := oasetup.HoldUpgradeDirectory(filepath.Join(folder, "tools"))
	if err != nil {
		unlock()
		t.Fatal(err)
	}
	ledger := oasetup.UpgradeProgramLedger{Env: x.env, Scope: "user", Path: scope}
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body)))
	notes := oasetup.MoveOwnedUpgradePrograms(t.Context(), tools, record, ended, ledger,
		oasetup.UpgradeProgramOrigins{name: {digest: {}}})
	release()
	unlock()
	if len(notes) != 0 || fileExists(installed) {
		t.Fatalf("stage the program aside: %q", notes)
	}
	// The power cut: the installer is gone and a later installer rolls back.
	x.alive[ended.PID] = false
	x.env.Ended = func(id oasetup.ProcessIdentity) bool { return id == ended }
	later := holderFor(50)
	x.alive[later.PID] = true
	activated := 0
	if _, _, err := oasetup.ReleaseUnprovedUpgradeRollback(t.Context(), x.env, "user", later, func(context.Context) error {
		activated++
		return nil
	}); err != nil {
		t.Fatalf("the rollback of the ended update: %v", err)
	}
	if readAsideFile(t, installed) != body || activated != 1 {
		t.Fatalf("the program returned %v, activation ran %d times", fileExists(installed), activated)
	}
	if saved, _, err := x.env.Load("user"); err != nil || saved != nil {
		t.Fatalf("the ended update's exclusion stayed: %+v, %v", saved, err)
	}
}

// Every instance starts though an earlier one fails; the failures join.
func TestEveryInstanceStartsAfterOneFails(t *testing.T) {
	second := false
	err := oasetup.StartEachUpgradeInstance(t.Context(), "test", []func(context.Context) error{
		func(context.Context) error { return errors.New("signed out") },
		func(context.Context) error { second = true; return nil },
	})
	if err == nil || !second {
		t.Fatalf("the second instance started %v; result %v", second, err)
	}
}

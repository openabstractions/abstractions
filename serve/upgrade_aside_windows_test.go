package main

import (
	"bytes"
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

const upgradeAsideHelper = "OA_TEST_UPGRADE_ASIDE_HELPER"

// TestUpgradeAsideHelperProcess gives the library recovery fixture a real
// process occurrence that it can prove has or has not exited.
func TestUpgradeAsideHelperProcess(t *testing.T) {
	if os.Getenv(upgradeAsideHelper) != "1" {
		t.Skip("helper process only")
	}
	time.Sleep(30 * time.Second)
}

func moveFixtureUpgradeImagesAside(env oasetup.ExclusionEnv, scope string, folders []string, incoming string, predecessors []oasetup.RelatedProduct) []string {
	tools, release := oasetup.HoldSameUpgradeTools(incoming, predecessors, folders)
	if release != nil {
		defer release()
	}
	record, path, _ := env.Load(scope)
	var caller oasetup.ProcessIdentity
	if record != nil {
		caller, _ = env.AdmittedUpgradeInstaller(path, record)
	}
	return oasetup.MoveUpgradeImagesAsideFor(env, scope, folders, tools, caller, nil)
}

func settleUpgradeAside(env oasetup.ExclusionEnv, scope string, rollback bool) []string {
	record, path, err := env.Load(scope)
	if err != nil {
		return []string{err.Error()}
	}
	var caller oasetup.ProcessIdentity
	if record != nil {
		caller, _ = env.AdmittedUpgradeInstaller(path, record)
	}
	notes, _, err := oasetup.SettleUpgradeAsideOperation(env, scope, rollback, caller, false)
	if err != nil {
		notes = append(notes, err.Error())
	}
	return notes
}

func newUpgradeLibraryExclusion(t *testing.T) *testExclusion {
	t.Helper()
	x := newTestExclusion(t)
	x.env.Lock = oasetup.LockUpgradeScope
	x.env.Read = oasetup.ReadExclusionFile
	x.env.WriteContext = oasetup.WriteExclusionFileContext
	x.env.Remove = oasetup.RemoveExclusionFile
	x.env.Trusted = oasetup.TrustedExclusionFile
	x.env.Ended = oasetup.UpgradeInstallerEnded
	return x
}

func writeAsideFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readAsideFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The R6 to R7 upgrade required a restart because a process ran
// tools\openabstractions.exe when Windows Installer reached it. A running
// image refuses a new file at its name until begin-upgrade moves it aside.
func TestUpgradeAsideLetsANewFileReplaceARunningImage(t *testing.T) {
	tools, record, ledger := testUpgradeProgramAside(t)
	const name = "openabstractions.exe"
	installed := filepath.Join(tools.Name(), name)
	copyTestImage(t, installed)
	image, original, err := oasetup.OpenUpgradeProgramImage(tools, name, "user", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := image.Close(); err != nil {
		t.Fatal(err)
	}
	fixtureState := t.TempDir()
	child := startOwnedUpgradePresenter(t, installed, fixtureState, "fallback", "running")
	awaitUpgradePresenterMarker(t, fixtureState, "running.ready")
	origins := oasetup.UpgradeProgramOrigins{name: {original.Digest: {}}}
	if err := oasetup.StageUpgradeProgram(tools, name, record, holderFor(42), ledger, origins, testAdmitUpgradeProgram); err != nil {
		t.Fatal(err)
	}
	if fileExists(installed) {
		t.Fatal("the running image kept its installed name")
	}
	if err := os.WriteFile(installed, []byte("new"), 0o644); err != nil {
		t.Fatalf("the installer could not write the new image: %v", err)
	}
	nameOfRecord := oasetup.UpgradeAsideName(record)
	proof, err := ledger.Load(nameOfRecord)
	if err != nil || proof == nil || proof.Programs[name] != original {
		t.Fatalf("missing exact running-image receipt: %+v, %v", proof, err)
	}
	if err := oasetup.SettleUpgradeProgramAside(tools, proof, ledger, false, testAdmitUpgradeProgram); err == nil {
		t.Fatal("reported a running previous image had been deleted")
	}
	if err := child.command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-child.done:
	case <-testWait(t):
		t.Fatal("the owned previous program did not exit")
	}
	proof, err = ledger.Load(nameOfRecord)
	if err != nil || proof == nil || !proof.Committed {
		t.Fatalf("missing durable commit after running image refusal: %+v, %v", proof, err)
	}
	if err := oasetup.SettleUpgradeProgramAside(tools, proof, ledger, false, testAdmitUpgradeProgram); err != nil {
		t.Fatalf("finish after exit: %v", err)
	}
	if got := readAsideFile(t, installed); got != "new" {
		t.Fatalf("installed image %q", got)
	}
	if _, err := os.Lstat(filepath.Join(tools.Name(), oasetup.UpgradeProgramAsideFolder)); !os.IsNotExist(err) {
		t.Fatalf("aside directory left after commit: %v", err)
	}
}

func TestUpgradeAsideMovesOnlyInstalledMappedLibraries(t *testing.T) {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(filepath.Join(system, "version.dll"))
	if err != nil {
		t.Fatal(err)
	}
	predecessor, incoming := t.TempDir(), t.TempDir()
	folders := []string{predecessor, incoming}
	x := newTestExclusion(t)
	holder := holderFor(46)
	x.alive[holder.PID] = true
	if err := x.env.Begin("machine", folders, holder); err != nil {
		t.Fatal(err)
	}

	tools := filepath.Join(predecessor, "tools")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatal(err)
	}
	libraries := []string{"abstraction_ipc.dll", "abstraction_facade_appmodel.dll"}
	var modules []windows.Handle
	originalFiles := make(map[string]string)
	closeModules := func() {
		for _, module := range modules {
			if err := windows.FreeLibrary(module); err != nil {
				t.Error(err)
			}
		}
		modules = nil
	}
	t.Cleanup(closeModules)
	for _, name := range libraries {
		path := filepath.Join(tools, name)
		if err := os.WriteFile(path, original, 0o644); err != nil {
			t.Fatal(err)
		}
		originalFiles[name], err = fileid.FileKey(path)
		if err != nil {
			t.Fatal(err)
		}
		module, err := windows.LoadLibraryEx(path, 0, windows.LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR|windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
		if err != nil {
			t.Fatal(err)
		}
		modules = append(modules, module)
		if err := os.WriteFile(path, []byte("new"), 0o644); err == nil {
			t.Fatalf("%s did not reproduce an in-use image", name)
		}
		writeAsideFile(t, filepath.Join(incoming, "tools", name), "same name in incoming folder")
	}
	foreign := filepath.Join(tools, "unrelated.dll")
	writeAsideFile(t, foreign, "foreign")
	for _, name := range oasetup.UpgradeProcessNames {
		if filepath.Ext(name) == ".dll" {
			t.Fatalf("library role became a process target: %s", name)
		}
	}
	// Distinct registered/incoming folders leave the mapped predecessor
	// untouched. Nothing may be returned to that root at commit.
	if notes := moveFixtureUpgradeImagesAside(x.env, "machine", folders, incoming, []oasetup.RelatedProduct{{Location: predecessor}}); len(notes) != 0 {
		t.Fatalf("cross-root move: %q", notes)
	}
	if notes := settleUpgradeAside(x.env, "machine", false); len(notes) != 0 {
		t.Fatalf("cross-root commit: %q", notes)
	}
	for _, name := range libraries {
		raw, err := os.ReadFile(filepath.Join(tools, name))
		if err != nil || !bytes.Equal(raw, original) {
			t.Fatalf("cross-root move changed predecessor %s: %v", name, err)
		}
	}
	if _, err := os.Lstat(oasetup.UpgradeAsideRoot(predecessor)); !os.IsNotExist(err) {
		t.Fatalf("cross-root upgrade left a library for commit to re-expose: %v", err)
	}
	if notes := moveFixtureUpgradeImagesAside(x.env, "machine", folders, predecessor, []oasetup.RelatedProduct{{Location: predecessor}}); len(notes) != 0 {
		t.Fatalf("mapped predecessor move: %q", notes)
	}
	for _, name := range libraries {
		path := filepath.Join(tools, name)
		if fileExists(path) {
			t.Fatalf("mapped predecessor kept the installed name: %s", name)
		}
		if got := readAsideFile(t, filepath.Join(incoming, "tools", name)); got != "same name in incoming folder" {
			t.Fatalf("unregistered folder's %s changed: %q", name, got)
		}
	}
	if got := readAsideFile(t, foreign); got != "foreign" {
		t.Fatalf("unrelated file changed: %q", got)
	}
	if notes := settleUpgradeAside(x.env, "machine", true); len(notes) != 0 {
		t.Fatalf("rollback while mapped: %q", notes)
	}
	for _, name := range libraries {
		path := filepath.Join(tools, name)
		key, err := fileid.FileKey(path)
		if err != nil || key != originalFiles[name] {
			t.Fatalf("rollback changed the identity of %s: %v", name, err)
		}
		raw, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(raw, original) {
			t.Fatalf("rollback changed the contents of %s: %v", name, err)
		}
	}

	if notes := moveFixtureUpgradeImagesAside(x.env, "machine", folders, predecessor, []oasetup.RelatedProduct{{Location: predecessor}}); len(notes) != 0 {
		t.Fatalf("mapped predecessor move for commit: %q", notes)
	}
	for _, name := range libraries {
		writeAsideFile(t, filepath.Join(tools, name), "new")
	}
	var scheduled, later []string
	removeAtRestart, noteLater := oasetup.RemoveUpgradeLibraryAtRestart, oasetup.NoteUpgradeLibraryLater
	t.Cleanup(func() {
		oasetup.RemoveUpgradeLibraryAtRestart, oasetup.NoteUpgradeLibraryLater = removeAtRestart, noteLater
	})
	oasetup.RemoveUpgradeLibraryAtRestart = func(path string) error { scheduled = append(scheduled, path); return nil }
	oasetup.NoteUpgradeLibraryLater = func(_, note string) { later = append(later, note) }
	// A predecessor still mapped by a live process leaves the commit settled,
	// with its removal scheduled for the next restart.
	if notes := settleUpgradeAside(x.env, "machine", false); len(notes) != 0 {
		t.Fatalf("commit while mapped refused: %q", notes)
	}
	if len(scheduled) != len(libraries) || len(later) != len(libraries) {
		t.Fatalf("mapped predecessors not scheduled for restart removal: %q, %q", scheduled, later)
	}
	for _, name := range libraries {
		if got := readAsideFile(t, filepath.Join(tools, name)); got != "new" {
			t.Fatalf("commit while mapped changed replacement %s: %q", name, got)
		}
	}
	if notes := x.env.Release("machine"); len(notes) != 0 {
		t.Fatalf("release committed exclusion with mapped predecessors: %q", notes)
	}
	closeModules()
	if err := x.env.Begin("machine", folders, holderFor(47)); err != nil {
		t.Fatal(err)
	}
	if notes := moveFixtureUpgradeImagesAside(x.env, "machine", folders, predecessor, nil); len(notes) != 0 {
		t.Fatalf("later upgrade after module release: %q", notes)
	}
	for _, name := range libraries {
		if got := readAsideFile(t, filepath.Join(tools, name)); got != "new" {
			t.Fatalf("commit restored old %s over replacement: %q", name, got)
		}
	}
	if _, err := os.Lstat(oasetup.UpgradeAsideRoot(predecessor)); !os.IsNotExist(err) {
		t.Fatalf("commit left predecessor library custody: %v", err)
	}
}

func TestUpgradeAsideRefusesALibraryLinkedOutsideTheInstallation(t *testing.T) {
	folder := t.TempDir()
	external := filepath.Join(t.TempDir(), "foreign.dll")
	writeAsideFile(t, external, "foreign")
	path := filepath.Join(folder, "tools", "abstraction_ipc.dll")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(external, path); err != nil {
		t.Fatal(err)
	}
	x := newTestExclusion(t)
	holder := holderFor(48)
	x.alive[holder.PID] = true
	if err := x.env.Begin("machine", []string{folder}, holder); err != nil {
		t.Fatal(err)
	}
	notes := moveFixtureUpgradeImagesAside(x.env, "machine", []string{folder}, folder, []oasetup.RelatedProduct{{Location: folder}})
	if len(notes) != 1 || !strings.Contains(notes[0], "regular file with one installed name") ||
		readAsideFile(t, path) != "foreign" || readAsideFile(t, external) != "foreign" {
		t.Fatalf("hard-linked library was not preserved: %q", notes)
	}
}

func TestUpgradeAsideLibraryFailureRetainsSiblingRollback(t *testing.T) {
	folder := t.TempDir()
	x := newTestExclusion(t)
	holder := holderFor(47)
	x.alive[holder.PID] = true
	if err := x.env.Begin("machine", []string{folder}, holder); err != nil {
		t.Fatal(err)
	}
	tools := filepath.Join(folder, "tools")
	ipc := filepath.Join(tools, "abstraction_ipc.dll")
	appmodel := filepath.Join(tools, "abstraction_facade_appmodel.dll")
	writeAsideFile(t, ipc, "old IPC")
	writeAsideFile(t, appmodel, "old app model")
	name, err := windows.UTF16PtrFromString(appmodel)
	if err != nil {
		t.Fatal(err)
	}
	// A handle denying delete sharing can prevent relocation independently
	// of loading an image. Its exact file must stay at the original name.
	held, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = windows.CloseHandle(held) })
	notes := moveFixtureUpgradeImagesAside(x.env, "machine", []string{folder}, folder, []oasetup.RelatedProduct{{Location: folder}})
	if len(notes) != 1 || !strings.Contains(notes[0], "move "+appmodel+" aside") {
		t.Fatalf("failed sibling move: %q", notes)
	}
	if got := readAsideFile(t, appmodel); got != "old app model" {
		t.Fatalf("failed sibling move changed the original: %q", got)
	}
	if fileExists(ipc) {
		t.Fatal("successful first move did not free the replacement name")
	}
	if notes := settleUpgradeAside(x.env, "machine", true); len(notes) != 0 {
		t.Fatalf("rollback with failed sibling move: %q", notes)
	}
	if got := readAsideFile(t, ipc); got != "old IPC" {
		t.Fatalf("failed sibling move lost first rollback: %q", got)
	}
}

func TestUpgradeAsideLibraryRollbackKeepsBothAtAnOccupiedName(t *testing.T) {
	x := newUpgradeLibraryExclusion(t)
	folder := t.TempDir()
	name := oasetup.UpgradeAsideLibraries[0]
	installed := filepath.Join(folder, "tools", name)
	writeAsideFile(t, installed, "earlier library")
	holder := holderFor(41)
	x.alive[holder.PID] = true
	if err := x.env.Begin("user", []string{folder}, holder); err != nil {
		t.Fatal(err)
	}
	if notes := moveFixtureUpgradeImagesAside(x.env, "user", []string{folder}, folder, []oasetup.RelatedProduct{{Location: folder}}); len(notes) != 0 {
		t.Fatalf("stage the exact library: %q", notes)
	}
	record, _, err := x.env.Load("user")
	if err != nil || record == nil {
		t.Fatalf("need the active library record: %+v, %v", record, err)
	}
	aside := filepath.Join(oasetup.UpgradeAsideRoot(folder), oasetup.UpgradeAsideName(record), name)
	writeAsideFile(t, installed, "later library")
	prepare := func(*oasetup.UpgradeExclusion) error {
		t.Fatal("prepared a runtime start after incomplete library settlement")
		return nil
	}
	if notes, _, err := oasetup.SettleUpgradeAsideBeforeRelease(t.Context(), x.env, "user", true, holder, true, nil, prepare); len(notes) == 0 || err == nil {
		t.Fatalf("an occupied library name was reported restored: %q, %v", notes, err)
	}
	if remaining, _, err := x.env.Load("user"); err != nil || remaining == nil {
		t.Fatalf("incomplete library settlement released the exclusion: %+v, %v", remaining, err)
	}
	if readAsideFile(t, installed) != "later library" || readAsideFile(t, aside) != "earlier library" {
		t.Fatal("incomplete rollback changed one of the held library copies")
	}
}

func TestRuntimeRollbackRequiresCompleteLibraryCustodyInEitherScope(t *testing.T) {
	for _, scope := range []string{"user", "machine"} {
		for _, mode := range []string{"none", "missing folder", "invalid record", "unrecorded folder", "missing file", "already back", "restore"} {
			t.Run(scope+"/"+mode, func(t *testing.T) {
				x := newTestExclusion(t)
				folder := t.TempDir()
				tools := filepath.Join(folder, "tools")
				name := oasetup.UpgradeAsideLibraries[0]
				installed := filepath.Join(tools, name)
				const body = "inert original library"
				if err := os.Mkdir(tools, 0o700); err != nil {
					t.Fatal(err)
				}
				caller := holderFor(41)
				x.alive[caller.PID] = true
				if err := x.env.Begin(scope, []string{folder}, caller); err != nil {
					t.Fatal(err)
				}
				guard, path, err := x.env.Load(scope)
				if err != nil || guard == nil {
					t.Fatalf("read the fixture exclusion: %+v, %v", guard, err)
				}
				ledger := oasetup.UpgradeLibraryLedger{Env: x.env, Scope: scope, Path: path}
				record := oasetup.UpgradeAsideName(guard)
				aside := filepath.Join(oasetup.UpgradeAsideRoot(folder), record)
				proofPath, err := ledger.ProofPath(record)
				if err != nil {
					t.Fatal(err)
				}
				switch mode {
				case "invalid record":
					if err := x.env.Write(proofPath, scope, []byte("invalid library record")); err != nil {
						t.Fatal(err)
					}
				case "unrecorded folder":
					if err := os.MkdirAll(aside, 0o700); err != nil {
						t.Fatal(err)
					}
				case "missing folder", "missing file", "already back":
					toolsKey, err := fileid.FileKey(tools)
					if err != nil {
						t.Fatal(err)
					}
					asideKey, fileKey := "fixture absent folder", "fixture absent library"
					if mode != "missing folder" {
						if err := os.MkdirAll(aside, 0o700); err != nil {
							t.Fatal(err)
						}
						asideKey, err = fileid.FileKey(aside)
						if err != nil {
							t.Fatal(err)
						}
					}
					if mode == "already back" {
						writeAsideFile(t, installed, body)
						fileKey, err = fileid.FileKey(installed)
						if err != nil {
							t.Fatal(err)
						}
					}
					proof := &oasetup.UpgradeLibraryProof{Version: 1, Scope: scope, Record: record, Installer: caller,
						Mover: caller, Begun: guard.Begun, Tools: toolsKey, Aside: asideKey, Libraries: map[string]string{name: fileKey}}
					if err := ledger.Store(proof); err != nil {
						t.Fatal(err)
					}
				case "restore":
					writeAsideFile(t, installed, body)
					if notes := moveFixtureUpgradeImagesAside(x.env, scope, []string{folder}, folder, []oasetup.RelatedProduct{{Location: folder}}); len(notes) != 0 {
						t.Fatalf("stage the exact library: %q", notes)
					}
				}
				want := mode == "none" || mode == "already back" || mode == "restore"
				prepared := false
				prepare := func(*oasetup.UpgradeExclusion) error {
					prepared = true
					if mode != "none" && readAsideFile(t, installed) != body {
						t.Fatal("runtime preparation did not observe the original library")
					}
					return nil
				}
				_, _, err = oasetup.SettleUpgradeAsideBeforeRelease(t.Context(), x.env, scope, true, caller, true, nil, prepare)
				if (err == nil) != want || prepared != want {
					t.Fatalf("wanted prepared=%t, observed prepared=%t err=%v", want, prepared, err)
				}
				if remaining, _, err := x.env.Load(scope); err != nil || (remaining == nil) != want {
					t.Fatalf("rollback left the wrong exclusion state: %+v, %v", remaining, err)
				}
				if mode == "invalid record" && readAsideFile(t, proofPath) != "invalid library record" {
					t.Fatal("rollback changed an invalid library record")
				}
			})
		}
	}
}

func TestUpgradeRollbackPreparesBeforeReleaseAndNeverWithoutAnExclusion(t *testing.T) {
	x := newTestExclusion(t)
	root := t.TempDir()
	holder := holderFor(41)
	x.alive[holder.PID] = true
	if err := x.env.Begin("user", []string{root}, holder); err != nil {
		t.Fatal(err)
	}
	locked := false
	x.env.Lock = func(context.Context, string, string) (func(), error) {
		locked = true
		return func() { locked = false }, nil
	}
	proofErr := errors.New("fixture program authentication refused")
	prepared := 0
	prepare := func(record *oasetup.UpgradeExclusion) error {
		current, _, err := x.env.Load("user")
		if !locked || err != nil || current == nil || current.Installer != record.Installer {
			t.Fatalf("start proof did not run under the exact exclusion: %+v, %v", current, err)
		}
		prepared++
		return proofErr
	}
	if _, _, err := oasetup.SettleUpgradeAsideBeforeRelease(t.Context(), x.env, "user", true, holder, true, nil, prepare); !errors.Is(err, proofErr) || prepared != 1 || locked {
		t.Fatalf("failed start proof did not settle and release: %v, %d, locked=%v", err, prepared, locked)
	}
	if remaining, _, err := x.env.Load("user"); err != nil || remaining != nil {
		t.Fatalf("failed start proof did not release its exclusion: %+v, %v", remaining, err)
	}
	if _, _, err := oasetup.SettleUpgradeAsideBeforeRelease(t.Context(), x.env, "user", true, holder, true, nil, prepare); err != nil || prepared != 1 {
		t.Fatalf("a fallback prepared a start without an exclusion: %v, %d", err, prepared)
	}
}

func TestRollbackStartRequiresTheProvedCurrentInstallerWithoutAnyMovedFiles(t *testing.T) {
	for _, mode := range []string{"unknown birth", "unreadable", "departed during preparation", "aside during preparation", "joined still active", "joined ended"} {
		t.Run(mode, func(t *testing.T) {
			x := newTestExclusion(t)
			caller, joined := holderFor(41), holderFor(42)
			if mode == "unknown birth" {
				caller.Created = 0
			}
			tools := filepath.Join(t.TempDir(), "tools")
			if err := os.Mkdir(tools, 0o700); err != nil {
				t.Fatal(err)
			}
			x.alive[caller.PID] = true
			if err := x.env.Begin("machine", []string{filepath.Dir(tools)}, caller); err != nil {
				t.Fatal(err)
			}
			if mode == "joined still active" || mode == "joined ended" {
				record, path, err := x.env.Load("machine")
				if err != nil || record == nil {
					t.Fatalf("fixture scope unavailable: %+v %v", record, err)
				}
				if err := x.env.StoreJoinedUpgrade(t.Context(), path, record, joined); err != nil {
					t.Fatal(err)
				}
				x.env.Ended = func(process oasetup.ProcessIdentity) bool { return process == joined && mode == "joined ended" }
			}
			strict := mode != "unreadable"
			x.env.ProveLive = func(process oasetup.ProcessIdentity) bool { return process == caller && strict }
			prepared := false
			prepare := func(record *oasetup.UpgradeExclusion) error {
				prepared = true
				if mode == "departed during preparation" {
					strict = false
				}
				if mode == "aside during preparation" {
					path := filepath.Join(tools, oasetup.UpgradeProgramAsideFolder, oasetup.UpgradeAsideName(record), "other.txt")
					writeAsideFile(t, path, "unrecorded late fixture")
				}
				return nil
			}
			_, _, err := oasetup.SettleUpgradeAsideBeforeRelease(t.Context(), x.env, "machine", true, caller, true, nil, prepare)
			wantRelease := mode == "joined ended"
			wantPrepare := wantRelease || mode == "departed during preparation" || mode == "aside during preparation"
			if (err == nil) != wantRelease || prepared != wantPrepare {
				t.Fatalf("unexpected preparation and release: prepared=%v err=%v", prepared, err)
			}
			if guard, _, err := x.env.Load("machine"); err != nil || (guard == nil) != wantRelease {
				t.Fatalf("unexpected retained exclusion: %+v, %v", guard, err)
			}
		})
	}
}

func TestUpgradeCommitKeepsExclusionOnBothProgramProofRefusals(t *testing.T) {
	for _, early := range []bool{true, false} {
		x := newTestExclusion(t)
		root := t.TempDir()
		holder := holderFor(41)
		x.alive[holder.PID] = true
		if err := x.env.Begin("user", []string{root}, holder); err != nil {
			t.Fatal(err)
		}
		refused := errors.New("fixture program proof refused")
		verify := func(*oasetup.UpgradeExclusion) error {
			if early {
				return refused
			}
			return nil
		}
		finish := func(*oasetup.UpgradeExclusion) error {
			if early {
				t.Fatal("an early commit proof refusal reached final program readback")
			}
			return refused
		}
		if _, _, err := oasetup.SettleUpgradeAsideBeforeRelease(t.Context(), x.env, "user", false, holder, true, verify, finish); !errors.Is(err, refused) {
			t.Fatalf("commit ignored the program proof refusal: %v", err)
		}
		if remaining, _, err := x.env.Load("user"); err != nil || remaining == nil {
			t.Fatalf("failed commit released the excluded folder: %+v, %v", remaining, err)
		}
	}
}

func TestUpgradeCommitReportsWhenThereWasNoExclusionToRelease(t *testing.T) {
	x := newTestExclusion(t)
	folder := t.TempDir()
	holder := holderFor(41)
	x.alive[holder.PID] = true
	if err := x.env.Begin("user", []string{folder}, holder); err != nil {
		t.Fatal(err)
	}
	prepared := 0
	verify := func(*oasetup.UpgradeExclusion) error {
		prepared++
		return nil
	}
	for i, want := range []string{"user upgrade exclusion released\n", "no user upgrade exclusion was held\n"} {
		_, notes, err := oasetup.SettleUpgradeAsideBeforeRelease(t.Context(), x.env, "user", false, holder, true, nil, verify)
		if err != nil || prepared != 1 {
			t.Fatalf("commit %d: prepared=%d err=%v", i, prepared, err)
		}
		var output bytes.Buffer
		if err := oasetup.PrintUpgradeRelease(&output, "user", notes); err != nil || output.String() != want {
			t.Fatalf("commit %d: output=%q err=%v", i, output.String(), err)
		}
	}
}

func TestUpgradeAsideKeepsProgramsWithNoEarlierPackageProof(t *testing.T) {
	x := newTestExclusion(t)
	folder := t.TempDir()
	holder := holderFor(41)
	x.alive[holder.PID] = true
	if err := x.env.Begin("user", []string{folder}, holder); err != nil {
		t.Fatal(err)
	}
	tools := filepath.Join(folder, "tools")
	core := filepath.Join(tools, "openabstractions.exe")
	writeAsideFile(t, core, "unproved core")
	if notes := moveFixtureUpgradeImagesAside(x.env, "user", []string{folder}, folder, []oasetup.RelatedProduct{{Location: folder}}); len(notes) != 0 {
		t.Fatalf("inspection: %q", notes)
	}
	if notes := settleUpgradeAside(x.env, "user", true); len(notes) != 0 {
		t.Fatalf("rollback: %q", notes)
	}
	if readAsideFile(t, core) != "unproved core" {
		t.Fatal("the program changed without exact earlier package proof")
	}
	if _, err := os.Lstat(filepath.Join(tools, oasetup.UpgradeProgramAsideFolder)); !os.IsNotExist(err) {
		t.Fatalf("unproved program acquired an aside directory: %v", err)
	}
}

func TestUpgradeAsideRetainsFilesOutsideItsExactImageRoles(t *testing.T) {
	folder := t.TempDir()
	aside := filepath.Join(oasetup.UpgradeAsideRoot(folder), "prior")
	for _, name := range []string{"foreign.exe", "unrecognized.dll", "ABSTRACTION_IPC.DLL"} {
		writeAsideFile(t, filepath.Join(aside, name), "not owned")
	}
	notes := finishUpgradeAsideDir(folder, aside)
	if len(notes) != 3 {
		t.Fatalf("expected three unowned files to be retained: %q", notes)
	}
	for _, name := range []string{"foreign.exe", "unrecognized.dll", "ABSTRACTION_IPC.DLL"} {
		if got := readAsideFile(t, filepath.Join(aside, name)); got != "not owned" {
			t.Fatalf("%s changed: %q", name, got)
		}
		if fileExists(filepath.Join(folder, "tools", name)) {
			t.Fatalf("unowned %s moved into the install", name)
		}
	}
}

func TestUpgradeAsideUnverifiedInstallerRequiresExactSnapshotLeaf(t *testing.T) {
	admitted := oasetup.ProcessIdentity{PID: 41, Image: "msiexec.exe"}
	for _, image := range []string{"", "MSIEXEC.EXE", "other.exe"} {
		if oasetup.SameUpgradeInstaller(admitted, oasetup.ProcessIdentity{PID: admitted.PID, Image: image}) {
			t.Fatalf("unverified snapshot %q inherited custody", image)
		}
	}
	if !oasetup.SameUpgradeInstaller(admitted, admitted) {
		t.Fatal("same legacy snapshot no longer matches")
	}
}

// Old v1 program files have no durable proof. Upgrades leave them alone.
func TestUpgradeAsideLeavesEarlierV1ProgramsWhereTheyAre(t *testing.T) {
	x := newTestExclusion(t)
	folder := t.TempDir()
	holder := holderFor(42)
	x.alive[holder.PID] = true
	if err := x.env.Begin("machine", []string{folder}, holder); err != nil {
		t.Fatal(err)
	}
	tools := filepath.Join(folder, "tools")
	stale := filepath.Join(oasetup.UpgradeAsideRoot(folder), "7-1")
	writeAsideFile(t, filepath.Join(tools, "openabstractions.exe"), "current core")
	writeAsideFile(t, filepath.Join(stale, "openabstractions.exe"), "stale core")
	writeAsideFile(t, filepath.Join(stale, "modelhostd.exe"), "only modelhost")
	if notes := moveFixtureUpgradeImagesAside(x.env, "machine", []string{folder}, folder, nil); len(notes) != 2 {
		t.Fatalf("legacy files were not accounted for: %q", notes)
	}
	if notes := settleUpgradeAside(x.env, "machine", true); len(notes) != 0 {
		t.Fatalf("rollback: %q", notes)
	}
	if got := readAsideFile(t, filepath.Join(tools, "openabstractions.exe")); got != "current core" {
		t.Fatalf("rollback restored %q", got)
	}
	if got := readAsideFile(t, filepath.Join(stale, "openabstractions.exe")); got != "stale core" {
		t.Fatalf("the unproved earlier core changed: %q", got)
	}
	if got := readAsideFile(t, filepath.Join(stale, "modelhostd.exe")); got != "only modelhost" || fileExists(filepath.Join(tools, "modelhostd.exe")) {
		t.Fatalf("an unproved earlier image was moved or changed: %q", got)
	}
}

func TestUpgradeAsideReleaseWithoutRecordDoesNotCreateScope(t *testing.T) {
	x := newTestExclusion(t)
	x.env.Lock = oasetup.LockUpgradeScope
	notes, released, err := oasetup.SettleUpgradeAsideOperation(x.env, "user", false, oasetup.ProcessIdentity{}, true)
	if err != nil || len(notes) != 0 || len(released) != 1 {
		t.Fatalf("release absent record: notes=%q released=%q err=%v", notes, released, err)
	}
	if _, err := os.Stat(filepath.Join(x.dir, "user")); !os.IsNotExist(err) {
		t.Fatalf("release created absent scope: %v", err)
	}
}

func TestUpgradeAsideReleaseReadErrorDoesNotCreateScope(t *testing.T) {
	x := newTestExclusion(t)
	x.env.Lock = oasetup.LockUpgradeScope
	x.env.Read = func(string) ([]byte, error) { return nil, os.ErrPermission }
	_, _, err := oasetup.SettleUpgradeAsideOperation(x.env, "user", false, oasetup.ProcessIdentity{}, true)
	if err == nil || !strings.Contains(err.Error(), "permission") {
		t.Fatalf("unreadable record accepted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(x.dir, "user")); !os.IsNotExist(err) {
		t.Fatalf("release created scope for unreadable record: %v", err)
	}
}

func TestUpgradeAsideWithoutRecordMovesNothing(t *testing.T) {
	x := newTestExclusion(t)
	folder := t.TempDir()
	core := filepath.Join(folder, "tools", "openabstractions.exe")
	writeAsideFile(t, core, "core")
	if notes := moveFixtureUpgradeImagesAside(x.env, "machine", []string{folder}, folder, nil); len(notes) != 1 || !strings.Contains(notes[0], "no exclusion record") {
		t.Fatalf("notes %q", notes)
	}
	if !fileExists(core) {
		t.Fatal("moved an image without a record for commit and rollback")
	}
	if notes := settleUpgradeAside(x.env, "machine", false); len(notes) != 0 {
		t.Fatalf("settle without record: %q", notes)
	}
}

func TestUpgradeAsideLibraryCustodyRejectsSubstitution(t *testing.T) {
	const role = "abstraction_ipc.dll"
	for _, phase := range []string{"rollback", "commit", "deferred cleanup", "tools replacement", "before rename"} {
		t.Run(phase, func(t *testing.T) {
			x := newUpgradeLibraryExclusion(t)
			folder := t.TempDir()
			tools := filepath.Join(folder, "tools")
			installed := filepath.Join(tools, role)
			writeAsideFile(t, installed, "installed original")
			folders := []string{folder}
			holder := holderFor(49)
			x.alive[holder.PID] = true
			if err := x.env.Begin("user", folders, holder); err != nil {
				t.Fatal(err)
			}
			record, path, err := x.env.Load("user")
			if err != nil || record == nil {
				t.Fatalf("fixture record: %v", err)
			}
			asideDir := filepath.Join(oasetup.UpgradeAsideRoot(folder), oasetup.UpgradeAsideName(record))
			backup := filepath.Join(asideDir, role)
			ledger := oasetup.UpgradeLibraryLedger{Env: x.env, Scope: "user", Path: path}
			rename := func(source, destination string) {
				t.Helper()
				if err := os.Rename(source, destination); err != nil {
					t.Fatal(err)
				}
			}
			if phase == "before rename" {
				// A destination collision stops the native rename after the
				// intent was recorded. The installed original remains intact.
				writeAsideFile(t, backup, "foreign")
			}
			notes := moveFixtureUpgradeImagesAside(x.env, "user", folders, folder, []oasetup.RelatedProduct{{Location: folder}})
			if (len(notes) != 0) != (phase == "before rename") {
				t.Fatalf("begin-upgrade: %q", notes)
			}
			proof, err := ledger.Load(oasetup.UpgradeAsideName(record))
			if err != nil || proof == nil || proof.Libraries[role] == "" {
				t.Fatalf("begin-upgrade intent: %v", err)
			}
			expectedInstalled := "installed original"
			if phase != "before rename" {
				expectedInstalled = "new installed"
				writeAsideFile(t, installed, expectedInstalled)
			}
			switch phase {
			case "rollback", "deferred cleanup":
				rename(backup, filepath.Join(asideDir, "original.dll"))
				writeAsideFile(t, backup, "foreign")
			case "commit":
				rename(asideDir, asideDir+"-original")
				writeAsideFile(t, backup, "foreign")
			case "tools replacement":
				rename(tools, tools+"-original")
				writeAsideFile(t, installed, expectedInstalled)
				if err := os.Mkdir(oasetup.UpgradeAsideRoot(folder), 0o755); err != nil {
					t.Fatal(err)
				}
				rename(filepath.Join(tools+"-original", oasetup.UpgradeAsideFolder, filepath.Base(asideDir)), asideDir)
			}
			if phase == "deferred cleanup" {
				// Commit sees the right directories, but the wrong file.
				// A later sweep must independently refuse the same impostor.
				notes = settleUpgradeAside(x.env, "user", false)
				if !strings.Contains(strings.Join(notes, "\n"), "custody file changed") {
					t.Fatalf("commit accepted a substituted file: %q", notes)
				}
				if notes := x.env.Release("user"); len(notes) != 0 {
					t.Fatalf("release: %q", notes)
				}
				if err := x.env.Begin("user", folders, holderFor(50)); err != nil {
					t.Fatal(err)
				}
				notes = moveFixtureUpgradeImagesAside(x.env, "user", folders, folder, nil)
			} else {
				notes = settleUpgradeAside(x.env, "user", phase != "commit")
			}
			mismatch := "custody file changed"
			expectedBackup := "foreign"
			if phase == "commit" || phase == "tools replacement" {
				mismatch = "custody directories changed"
			}
			if phase == "tools replacement" {
				expectedBackup = "installed original"
			}
			if !strings.Contains(strings.Join(notes, "\n"), mismatch) {
				t.Fatalf("settlement accepted a substituted object: %q", notes)
			}
			if got := readAsideFile(t, installed); got != expectedInstalled {
				t.Fatalf("settlement changed the installed name: %q", got)
			}
			if got := readAsideFile(t, backup); got != expectedBackup {
				t.Fatalf("settlement changed the backup name: %q", got)
			}
		})
	}
}

func TestUpgradeAsideRecoversAbandonedOriginal(t *testing.T) {
	const role = "abstraction_ipc.dll"
	for _, phase := range []string{"before rename", "after rename", "committed without replacement", "live old installer", "existing installed leaf", "cross-root"} {
		t.Run(phase, func(t *testing.T) {
			x := newUpgradeLibraryExclusion(t)
			folder := t.TempDir()
			installed := filepath.Join(folder, "tools", role)
			writeAsideFile(t, installed, "original")
			originalKey, err := fileid.FileKey(installed)
			if err != nil {
				t.Fatal(err)
			}
			self := testProgram(t)
			helper := exec.Command(self, "-test.run=^TestUpgradeAsideHelperProcess$")
			helper.Env = append(os.Environ(), upgradeAsideHelper+"=1")
			helper.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
			if err := helper.Start(); err != nil {
				t.Fatal(err)
			}
			old := holderFor(uint32(helper.Process.Pid))
			stop := func() {
				if helper.ProcessState == nil {
					_ = helper.Process.Kill()
					_ = helper.Wait()
				}
			}
			t.Cleanup(stop)
			handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, old.PID)
			if err != nil {
				t.Fatal(err)
			}
			old.Created, err = oasetup.HandleCreated(handle)
			windows.CloseHandle(handle)
			if err != nil {
				t.Fatal(err)
			}
			x.alive[old.PID] = true
			incoming := folder
			folders := []string{folder}
			if phase == "cross-root" {
				incoming = t.TempDir()
				writeAsideFile(t, filepath.Join(incoming, "tools", role), "other install")
				folders = append(folders, incoming)
			}
			predecessors := []oasetup.RelatedProduct{{Location: folder}}
			if err := x.env.Begin("user", folders, old); err != nil {
				t.Fatal(err)
			}
			record, path, err := x.env.Load("user")
			if err != nil || record == nil {
				t.Fatalf("old exclusion: %v", err)
			}
			backup := filepath.Join(oasetup.UpgradeAsideRoot(folder), oasetup.UpgradeAsideName(record), role)
			ledger := oasetup.UpgradeLibraryLedger{Env: x.env, Scope: "user", Path: path}
			if phase == "before rename" {
				// Record the intent through begin-upgrade, then remove the
				// collision that stopped the rename before the simulated exit.
				writeAsideFile(t, backup, "collision")
			}
			notes := moveFixtureUpgradeImagesAside(x.env, "user", folders, folder, predecessors)
			if (len(notes) != 0) != (phase == "before rename") {
				t.Fatalf("old move: %q", notes)
			}
			if phase == "before rename" {
				if err := os.Remove(backup); err != nil {
					t.Fatal(err)
				}
			}
			if phase == "existing installed leaf" {
				writeAsideFile(t, installed, "successor")
			}
			if phase == "committed without replacement" {
				proof, err := ledger.Load(oasetup.UpgradeAsideName(record))
				if err != nil || proof == nil {
					t.Fatalf("load old proof: %v", err)
				}
				// Simulate commit reaching its durable marker and exiting
				// before it could settle the original to an absent leaf.
				proof.Committed = true
				if err := ledger.Store(proof); err != nil {
					t.Fatal(err)
				}
			}
			if phase != "live old installer" {
				stop()
			}
			// Admission may ignore an expired unverified holder. Recovery
			// must still independently prove that its occurrence has ended.
			x.alive[old.PID] = false
			active := holderFor(51)
			x.alive[active.PID] = true
			if err := x.env.Begin("user", folders, active); err != nil {
				t.Fatal(err)
			}
			notes = moveFixtureUpgradeImagesAside(x.env, "user", folders, incoming, predecessors)
			if phase == "live old installer" || phase == "existing installed leaf" || phase == "cross-root" {
				if len(notes) == 0 || readAsideFile(t, backup) != "original" {
					t.Fatalf("the stale transaction lost custody: %q", notes)
				}
				if notes := settleUpgradeAside(x.env, "user", true); len(notes) != 0 {
					t.Fatalf("new rollback: %q", notes)
				}
				if phase == "existing installed leaf" && readAsideFile(t, installed) != "successor" {
					t.Fatal("recovery overwrote the existing installed leaf")
				}
				if phase != "existing installed leaf" && fileExists(installed) {
					t.Fatal("the stale original was re-exposed")
				}
				return
			}
			if len(notes) != 0 || fileExists(backup) || fileExists(installed) {
				t.Fatalf("retry did not take custody of the recovered original: %q", notes)
			}
			for range 2 {
				if notes := settleUpgradeAside(x.env, "user", true); len(notes) != 0 {
					t.Fatalf("retry rollback: %q", notes)
				}
				key, err := fileid.FileKey(installed)
				if err != nil || key != originalKey {
					t.Fatalf("retry rollback lost the exact original: %v", err)
				}
			}
		})
	}
}

func TestUpgradeAsideToolsBindingSurvivesAdmissionWindow(t *testing.T) {
	folder := t.TempDir()
	tools := filepath.Join(folder, "tools")
	installed := filepath.Join(tools, "abstraction_ipc.dll")
	writeAsideFile(t, installed, "registered original")
	held, release := oasetup.HoldSameUpgradeTools(folder, []oasetup.RelatedProduct{{Location: folder}}, []string{folder})
	if held == nil {
		t.Fatal("could not hold the registered tools directory")
	}
	defer release()
	if err := os.Rename(tools, tools+"-displaced"); err == nil {
		t.Fatal("the registered tools directory could be displaced during admission")
	}
}

func TestUpgradeAsideSettlementRequiresAdmittedInstaller(t *testing.T) {
	for _, phase := range []string{"delayed action", "joined Burn chain", "unverified legacy user"} {
		t.Run(phase, func(t *testing.T) {
			x := newUpgradeLibraryExclusion(t)
			folder := t.TempDir()
			folders := []string{folder}
			tools := filepath.Join(folder, "tools")
			dll := filepath.Join(tools, "abstraction_ipc.dll")
			exe := filepath.Join(tools, "openabstractions.exe")
			writeAsideFile(t, dll, "original DLL")
			writeAsideFile(t, exe, "original EXE")
			old, current := holderFor(81), holderFor(82)
			switch phase {
			case "delayed action":
				// Same PID with a different creation time still denotes a
				// distinct occurrence and cannot settle the new transaction.
				old.PID = current.PID
				if err := x.env.Begin("user", folders, old); err != nil {
					t.Fatal(err)
				}
			case "joined Burn chain":
				x.alive[old.PID] = true
				const token = "0123456789abcdef0123456789abcdef"
				if err := x.env.BeginContext(t.Context(), "user", folders, old, token); err != nil {
					t.Fatal(err)
				}
				if err := x.env.BeginContext(t.Context(), "user", folders, current, token); err != nil {
					t.Fatal(err)
				}
			case "unverified legacy user":
				current.Created = 0
			}
			if phase != "joined Burn chain" {
				if err := x.env.Begin("user", folders, current); err != nil {
					t.Fatal(err)
				}
			}
			x.alive[current.PID] = true
			notes := moveFixtureUpgradeImagesAside(x.env, "user", folders, folder, []oasetup.RelatedProduct{{Location: folder}})
			if phase == "unverified legacy user" {
				if len(notes) != 1 || !strings.Contains(notes[0], "creation time is unavailable") {
					t.Fatalf("unverified holder diagnostic: %q", notes)
				}
			} else if len(notes) != 0 {
				t.Fatalf("begin: %q", notes)
			}
			if !fileExists(exe) {
				t.Fatal("the unproved EXE moved")
			}
			if phase == "unverified legacy user" {
				if got := readAsideFile(t, dll); got != "original DLL" {
					t.Fatalf("unverified parent unexpectedly moved the DLL: %q", got)
				}
			} else {
				if fileExists(dll) {
					t.Fatal("the admitted installer did not move the DLL")
				}
				for _, rollback := range []bool{false, true} {
					if _, _, err := oasetup.SettleUpgradeAsideOperation(x.env, "user", rollback, old, true); err == nil {
						t.Fatal("an old installer occurrence acquired settlement authority")
					}
					if record, _, err := x.env.Load("user"); err != nil || record == nil {
						t.Fatalf("an old action released the successor's exclusion: %v", err)
					}
					if !fileExists(exe) || fileExists(dll) {
						t.Fatal("an old action changed the successor's file placement")
					}
				}
			}
			if notes, _, err := oasetup.SettleUpgradeAsideOperation(x.env, "user", true, current, true); err != nil || len(notes) != 0 {
				t.Fatalf("authorized rollback and release: %q %v", notes, err)
			}
			if record, _, err := x.env.Load("user"); err != nil || record != nil {
				t.Fatalf("the admitted action left the exclusion: %v", err)
			}
			if readAsideFile(t, exe) != "original EXE" || readAsideFile(t, dll) != "original DLL" {
				t.Fatal("authorized rollback did not leave the original tools")
			}
		})
	}
}

func TestUpgradeAsideBurnFallbackRequiresTheJoinedMSIToHaveExited(t *testing.T) {
	for _, phase := range []string{"exited", "live", "unknown", "wrong Burn", "commit", "successor"} {
		t.Run(phase, func(t *testing.T) {
			x := newTestExclusion(t)
			folder := t.TempDir()
			folders := []string{folder}
			dll := filepath.Join(folder, "tools", "abstraction_ipc.dll")
			writeAsideFile(t, dll, "original DLL")
			burn, msi := holderFor(91), holderFor(92)
			x.alive[burn.PID] = true
			x.alive[msi.PID] = true
			locked := false
			x.env.Lock = func(_ context.Context, _, _ string) (func(), error) {
				if locked {
					t.Fatal("scope lock acquired twice")
				}
				locked = true
				return func() { locked = false }, nil
			}
			exitChecks := 0
			if phase != "unknown" {
				x.env.Ended = func(holder oasetup.ProcessIdentity) bool {
					if !locked || holder != msi {
						t.Fatalf("exit check outside scope lock or against wrong MSI: %+v", holder)
					}
					exitChecks++
					return phase != "live"
				}
			}
			const token = "0123456789abcdef0123456789abcdef"
			if err := x.env.BeginContext(t.Context(), "machine", folders, burn, token); err != nil {
				t.Fatal(err)
			}
			if err := x.env.BeginContext(t.Context(), "machine", folders, msi, token); err != nil {
				t.Fatal(err)
			}
			if notes := moveFixtureUpgradeImagesAside(x.env, "machine", folders, folder, []oasetup.RelatedProduct{{Location: folder}}); len(notes) > 0 || fileExists(dll) {
				t.Fatalf("joined MSI did not stage original DLL: %q", notes)
			}
			expectedOwner := burn
			if phase == "successor" {
				x.alive[burn.PID] = false
				expectedOwner = holderFor(93)
				if err := x.env.Begin("machine", folders, expectedOwner); err != nil {
					t.Fatal(err)
				}
			}
			caller := burn
			if phase == "wrong Burn" {
				caller.Created++
			}
			notes, _, err := oasetup.SettleUpgradeAsideOperation(x.env, "machine", phase != "commit", caller, true)
			record, _, loadErr := x.env.Load("machine")
			if phase == "exited" {
				if err != nil || len(notes) != 0 || loadErr != nil || record != nil || readAsideFile(t, dll) != "original DLL" || exitChecks != 1 {
					t.Fatalf("Burn fallback failed: %q err=%v loadErr=%v record=%+v exit checks=%d", notes, err, loadErr, record, exitChecks)
				}
				return
			}
			if err == nil || loadErr != nil || record == nil || record.Installer != expectedOwner || fileExists(dll) {
				t.Fatalf("unauthorized fallback changed custody: err=%v loadErr=%v record=%+v", err, loadErr, record)
			}
			if (phase == "live" && exitChecks != 1) || (phase != "live" && exitChecks != 0) {
				t.Fatalf("unexpected exit checks: %d", exitChecks)
			}
		})
	}
}

func TestUpgradeAsideLibraryRollbackRetiresACopyAlreadyRestored(t *testing.T) {
	x := newUpgradeLibraryExclusion(t)
	folder := t.TempDir()
	name := oasetup.UpgradeAsideLibraries[0]
	installed := filepath.Join(folder, "tools", name)
	writeAsideFile(t, installed, "earlier library")
	holder := holderFor(41)
	x.alive[holder.PID] = true
	if err := x.env.Begin("user", []string{folder}, holder); err != nil {
		t.Fatal(err)
	}
	if notes := moveFixtureUpgradeImagesAside(x.env, "user", []string{folder}, folder, []oasetup.RelatedProduct{{Location: folder}}); len(notes) != 0 {
		t.Fatalf("stage the exact library: %q", notes)
	}
	// Windows Installer's rollback has put the same earlier bytes back.
	writeAsideFile(t, installed, "earlier library")
	if notes, _, err := oasetup.SettleUpgradeAsideBeforeRelease(t.Context(), x.env, "user", true, holder, true, nil, nil); len(notes) != 0 || err != nil {
		t.Fatalf("restored duplicate refused the rollback release: %q, %v", notes, err)
	}
	if remaining, _, err := x.env.Load("user"); err != nil || remaining != nil {
		t.Fatalf("rollback kept the exclusion: %+v, %v", remaining, err)
	}
	if readAsideFile(t, installed) != "earlier library" {
		t.Fatal("rollback changed the restored library")
	}
}

func TestUpgradeAsideUserScopeNeverSchedulesARestartRemoval(t *testing.T) {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(filepath.Join(system, "version.dll"))
	if err != nil {
		t.Fatal(err)
	}
	x := newUpgradeLibraryExclusion(t)
	folder := t.TempDir()
	name := oasetup.UpgradeAsideLibraries[0]
	installed := filepath.Join(folder, "tools", name)
	if err := os.MkdirAll(filepath.Dir(installed), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installed, original, 0o644); err != nil {
		t.Fatal(err)
	}
	module, err := windows.LoadLibraryEx(installed, 0, windows.LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR|windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = windows.FreeLibrary(module) })
	holder := holderFor(42)
	x.alive[holder.PID] = true
	if err := x.env.Begin("user", []string{folder}, holder); err != nil {
		t.Fatal(err)
	}
	if notes := moveFixtureUpgradeImagesAside(x.env, "user", []string{folder}, folder, []oasetup.RelatedProduct{{Location: folder}}); len(notes) != 0 {
		t.Fatalf("stage the mapped library: %q", notes)
	}
	writeAsideFile(t, installed, "new")
	var scheduled, later []string
	removeAtRestart, noteLater := oasetup.RemoveUpgradeLibraryAtRestart, oasetup.NoteUpgradeLibraryLater
	t.Cleanup(func() {
		oasetup.RemoveUpgradeLibraryAtRestart, oasetup.NoteUpgradeLibraryLater = removeAtRestart, noteLater
	})
	oasetup.RemoveUpgradeLibraryAtRestart = func(path string) error { scheduled = append(scheduled, path); return nil }
	oasetup.NoteUpgradeLibraryLater = func(_, note string) { later = append(later, note) }
	// The per-user folder is writable by the person, so a path-based removal
	// in the boot session could be redirected by a link placed before restart.
	if notes := settleUpgradeAside(x.env, "user", false); len(notes) != 0 {
		t.Fatalf("user commit while mapped refused: %q", notes)
	}
	if len(scheduled) != 0 || len(later) != 1 || !strings.Contains(later[0], "next upgrade") {
		t.Fatalf("user-scope mapped predecessor: scheduled %q, notes %q", scheduled, later)
	}
	if readAsideFile(t, installed) != "new" {
		t.Fatal("user commit changed the replacement library")
	}
}

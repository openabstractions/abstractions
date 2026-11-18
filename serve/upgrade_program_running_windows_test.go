package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/testwait"
	"golang.org/x/sys/windows"
)

const upgradeAsideHelperEnv = "OA_UPGRADE_ASIDE_HELPER"

// TestUpgradeAsideHelperWaits is the running earlier program of the move
// tests: it waits until its standard input closes.
func TestUpgradeAsideHelperWaits(t *testing.T) {
	if os.Getenv(upgradeAsideHelperEnv) != "1" {
		return
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}

// startUpgradeAsideProgram runs the image at path, a copy of this test
// binary, until the returned stop is called.
func startUpgradeAsideProgram(t *testing.T, path string) func() {
	t.Helper()
	cmd := exec.Command(path, "-test.run", "^TestUpgradeAsideHelperWaits$")
	cmd.Env = append(os.Environ(), upgradeAsideHelperEnv+"=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		_ = stdin.Close()
		_ = cmd.Wait()
	}
	t.Cleanup(stop)
	return stop
}

func TestSettleUpgradeProgramCommitSucceedsWhileTheMovedProgramRuns(t *testing.T) {
	tools, record, ledger := testUpgradeProgramAside(t)
	self := testProgram(t)
	body, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	const name = "openabstractions.exe"
	installed := filepath.Join(tools.Name(), name)
	if err := os.WriteFile(installed, body, 0o755); err != nil {
		t.Fatal(err)
	}
	stop := startUpgradeAsideProgram(t, installed)
	origins := oasetup.UpgradeProgramOrigins{name: {fmt.Sprintf("sha256:%x", sha256.Sum256(body)): {}}}
	if err := oasetup.StageUpgradeProgram(tools, name, record, holderFor(42), ledger, origins, testAdmitUpgradeProgram); err != nil {
		t.Fatalf("the running program was not moved aside: %v", err)
	}
	writeAsideFile(t, installed, "incoming program")
	nameOfRecord := oasetup.UpgradeAsideName(record)
	proof, err := ledger.Load(nameOfRecord)
	if err != nil || proof == nil {
		t.Fatalf("expected the program record: %+v, %v", proof, err)
	}
	if err := oasetup.SettleUpgradeProgramAside(tools, proof, ledger, false, testAdmitUpgradeProgram); !errors.Is(err, oasetup.ErrUpgradeProgramsInUse) {
		t.Fatalf("commit with the earlier program running must succeed and wait for its removal, got %v", err)
	}
	if kept, err := ledger.Load(nameOfRecord); err != nil || kept == nil || !kept.Committed {
		t.Fatalf("the committed record must stay for the next update: %+v, %v", kept, err)
	}
	stop()
	kept, _ := ledger.Load(nameOfRecord)
	if err := oasetup.SettleUpgradeProgramAside(tools, kept, ledger, false, testAdmitUpgradeProgram); err != nil {
		t.Fatalf("settling after the earlier program ended: %v", err)
	}
	if readAsideFile(t, installed) != "incoming program" {
		t.Fatal("settlement changed the incoming program")
	}
	if _, err := os.Stat(filepath.Join(tools.Name(), oasetup.UpgradeProgramAsideFolder)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the aside folder stayed after the earlier program ended: %v", err)
	}
}

func TestUpgradeCensusCountsAProgramMovedAside(t *testing.T) {
	root := t.TempDir()
	tools, record, ledger := testUpgradeProgramAsideIn(t, filepath.Join(root, "tools"))
	const name = "openabstractionsw.exe"
	body := "earlier supervisor"
	writeAsideFile(t, filepath.Join(tools.Name(), name), body)
	origins := oasetup.UpgradeProgramOrigins{name: {fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body))): {}}}
	if err := oasetup.StageUpgradeProgram(tools, name, record, holderFor(42), ledger, origins, testAdmitUpgradeProgram); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(tools.Name(), oasetup.UpgradeProgramAsideFolder, oasetup.UpgradeAsideName(record), name)
	if ours, err := oasetup.InstalledUpgradeImage(moved, []string{root}); err != nil || !ours {
		t.Fatalf("a program moved aside escapes the update stop: %v, %v", ours, err)
	}
}

// A scanner holding the moved program without delete sharing makes the
// commit wait. After a restart removed the file, the next update settles the
// committed record whose file is gone, and its own aside folder differs.
func TestCommittedProgramRecordWaitsForAHeldFileAndTheNextUpdateSettlesIt(t *testing.T) {
	tools, record, ledger := testUpgradeProgramAside(t)
	const name, body = "openabstractions.exe", "earlier console"
	installed := filepath.Join(tools.Name(), name)
	writeAsideFile(t, installed, body)
	origins := oasetup.UpgradeProgramOrigins{name: {fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body))): {}}}
	if err := oasetup.StageUpgradeProgram(tools, name, record, holderFor(42), ledger, origins, testAdmitUpgradeProgram); err != nil {
		t.Fatal(err)
	}
	writeAsideFile(t, installed, "incoming program")
	nameOfRecord := oasetup.UpgradeAsideName(record)
	moved := filepath.Join(tools.Name(), oasetup.UpgradeProgramAsideFolder, nameOfRecord, name)
	scanner, err := oasetup.OpenUpgradeFile(moved, windows.FILE_READ_DATA, windows.FILE_SHARE_READ)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := ledger.Load(nameOfRecord)
	if err != nil || proof == nil {
		t.Fatalf("expected the program record: %+v, %v", proof, err)
	}
	if err := oasetup.SettleUpgradeProgramAside(tools, proof, ledger, false, testAdmitUpgradeProgram); !errors.Is(err, oasetup.ErrUpgradeProgramsInUse) {
		t.Fatalf("a held earlier program must make the commit wait, got %v", err)
	}
	if err := oasetup.CheckIncomingUpgradePrograms(tools, proof, ledger.Scope, nil); err != nil {
		t.Fatalf("the incoming program was not proved in place: %v", err)
	}
	if err := scanner.Close(); err != nil {
		t.Fatal(err)
	}
	// A restart removes the scheduled file.
	if err := os.Remove(moved); err != nil {
		t.Fatal(err)
	}
	next := &oasetup.UpgradeExclusion{Installer: holderFor(51), Begun: record.Begun.Add(1)}
	if oasetup.UpgradeAsideName(next) == nameOfRecord {
		t.Fatal("a second update reuses the aside folder a restart will clear")
	}
	if notes := oasetup.RecoverEarlierUpgradePrograms(tools, oasetup.UpgradeAsideName(next), ledger, testAdmitUpgradeProgram); len(notes) != 0 {
		t.Fatalf("the next update did not settle the committed record: %v", notes)
	}
	if got, err := ledger.Load(nameOfRecord); got != nil || err != nil {
		t.Fatalf("the committed record stayed: %+v, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(tools.Name(), oasetup.UpgradeProgramAsideFolder)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the aside folder stayed: %v", err)
	}
	if readAsideFile(t, installed) != "incoming program" {
		t.Fatal("settling changed the incoming program")
	}
}

// A moved program the incoming package lacks returns to its installed name
// while another moved program is held. The incoming check skips the returned
// one.
func TestIncomingCheckSkipsAProgramReturnedToItsName(t *testing.T) {
	tools, record, ledger := testUpgradeProgramAside(t)
	const held, optional = "openabstractions.exe", "modelpack.exe"
	origins := oasetup.UpgradeProgramOrigins{}
	for _, name := range []string{held, optional} {
		body := "earlier " + name
		writeAsideFile(t, filepath.Join(tools.Name(), name), body)
		origins[name] = map[string]struct{}{fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body))): {}}
		if err := oasetup.StageUpgradeProgram(tools, name, record, holderFor(42), ledger, origins, testAdmitUpgradeProgram); err != nil {
			t.Fatal(err)
		}
	}
	writeAsideFile(t, filepath.Join(tools.Name(), held), "incoming program")
	nameOfRecord := oasetup.UpgradeAsideName(record)
	scanner, err := oasetup.OpenUpgradeFile(filepath.Join(tools.Name(), oasetup.UpgradeProgramAsideFolder, nameOfRecord, held), windows.FILE_READ_DATA, windows.FILE_SHARE_READ)
	if err != nil {
		t.Fatal(err)
	}
	defer scanner.Close()
	proof, err := ledger.Load(nameOfRecord)
	if err != nil || proof == nil {
		t.Fatalf("expected the program record: %+v, %v", proof, err)
	}
	err = oasetup.SettleUpgradeProgramAside(tools, proof, ledger, false, testAdmitUpgradeProgram)
	var waiting *oasetup.UpgradeProgramsWaiting
	if !errors.As(err, &waiting) {
		t.Fatalf("a held earlier program must make the commit wait, got %v", err)
	}
	if readAsideFile(t, filepath.Join(tools.Name(), optional)) != "earlier "+optional {
		t.Fatal("the program the package lacks did not return to its name")
	}
	if err := oasetup.CheckIncomingUpgradePrograms(tools, proof, ledger.Scope, waiting.Restored); err != nil {
		t.Fatalf("the returned program failed the incoming check: %v", err)
	}
}

// The finish tries again while an earlier program is held. A program that
// returned to its installed name at the first try still counts as returned at
// the incoming check after the last one.
func TestFinishRemembersAReturnedProgramAcrossItsRetries(t *testing.T) {
	x := newUpgradeLibraryExclusion(t)
	folder := t.TempDir()
	const held, optional = "openabstractions.exe", "modelpack.exe"
	caller := holderFor(41)
	x.alive[caller.PID] = true
	origins := oasetup.UpgradeProgramOrigins{}
	for _, name := range []string{held, optional} {
		writeAsideFile(t, filepath.Join(folder, "tools", name), "earlier "+name)
		origins[name] = map[string]struct{}{fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("earlier "+name))): {}}
	}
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
	notes := oasetup.MoveOwnedUpgradePrograms(t.Context(), tools, record, caller, ledger, origins)
	release()
	unlock()
	if len(notes) != 0 {
		t.Fatalf("the programs were not moved aside: %q", notes)
	}
	writeAsideFile(t, filepath.Join(folder, "tools", held), "incoming program")
	moved := filepath.Join(folder, "tools", oasetup.UpgradeProgramAsideFolder, oasetup.UpgradeAsideName(record), held)
	scanner, err := oasetup.OpenUpgradeFile(moved, windows.FILE_READ_DATA, windows.FILE_SHARE_READ)
	if err != nil {
		t.Fatal(err)
	}
	defer scanner.Close()
	stop := oasetup.StopMovedUpgradePrograms
	t.Cleanup(func() { oasetup.StopMovedUpgradePrograms = stop })
	stops := 0
	oasetup.StopMovedUpgradePrograms = func(context.Context, []string, string) { stops++ }
	if _, _, err := oasetup.SettleUpgradeAsideBeforeRelease(t.Context(), x.env, "user", false, caller, true, nil, nil); err != nil {
		t.Fatalf("finish with a held program and a returned one failed: %v", err)
	}
	if stops != 1 {
		t.Fatalf("the finish did not reach its retries: %d stops", stops)
	}
	if got := readAsideFile(t, filepath.Join(folder, "tools", optional)); got != "earlier "+optional {
		t.Fatalf("the program the package lacks reads %q", got)
	}
	if saved, _, err := x.env.Load("user"); err != nil || saved != nil {
		t.Fatalf("finish kept the update lock: %+v, %v", saved, err)
	}
}

// A finish whose leftover is held releases the update lock, and the next
// update can begin.
func TestUpgradeFinishWithAHeldLeftoverReleasesTheLock(t *testing.T) {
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
	notes := oasetup.MoveOwnedUpgradePrograms(t.Context(), tools, record, caller, ledger, oasetup.UpgradeProgramOrigins{name: {digest: {}}})
	release()
	unlock()
	if len(notes) != 0 {
		t.Fatalf("the program was not moved aside: %q", notes)
	}
	writeAsideFile(t, installed, "incoming program")
	nameOfRecord := oasetup.UpgradeAsideName(record)
	moved := filepath.Join(folder, "tools", oasetup.UpgradeProgramAsideFolder, nameOfRecord, name)
	scanner, err := oasetup.OpenUpgradeFile(moved, windows.FILE_READ_DATA, windows.FILE_SHARE_READ)
	if err != nil {
		t.Fatal(err)
	}
	defer scanner.Close()
	if _, _, err := oasetup.SettleUpgradeAsideBeforeRelease(t.Context(), x.env, "user", false, caller, true, nil, nil); err != nil {
		t.Fatalf("finish with a held leftover failed: %v", err)
	}
	if saved, _, err := x.env.Load("user"); err != nil || saved != nil {
		t.Fatalf("finish kept the update lock: %+v, %v", saved, err)
	}
	if proof, err := ledger.Load(nameOfRecord); err != nil || proof == nil || !proof.Committed {
		t.Fatalf("the committed record must stay for the next update: %+v, %v", proof, err)
	}
	next := holderFor(51)
	x.alive[next.PID] = true
	if err := x.env.Begin("user", []string{folder}, next); err != nil {
		t.Fatalf("the next update could not take the lock: %v", err)
	}
}

const upgradeSupervisorHelperEnv = "OA_UPGRADE_SUPERVISOR_HELPER"

// TestUpgradeSupervisorHelperRestartsItsChild stands in for a supervisor: it
// keeps a child of its own image running and starts it again when it ends.
func TestUpgradeSupervisorHelperRestartsItsChild(t *testing.T) {
	switch os.Getenv(upgradeSupervisorHelperEnv) {
	case "supervisor":
		self, err := testProgramPath()
		if err != nil {
			os.Exit(2)
		}
		for {
			child := exec.Command(self, "-test.run", "^TestUpgradeSupervisorHelperRestartsItsChild$")
			child.Env = append(os.Environ(), upgradeSupervisorHelperEnv+"=child")
			if err := child.Run(); err != nil && child.ProcessState == nil {
				os.Exit(2)
			}
		}
	case "child":
		// The child runs until it is ended; the signal watcher keeps the
		// runtime from reporting a deadlock while it waits.
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, os.Interrupt)
		<-stop
		os.Exit(0)
	}
}

func upgradeProcessImagesRunning(t *testing.T, images ...string) []string {
	t.Helper()
	var running []string
	candidates, err := oasetup.UpgradeProcessSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range candidates {
		process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, candidate.PID)
		if err != nil {
			continue
		}
		buffer := make([]uint16, windows.MAX_LONG_PATH)
		size := uint32(len(buffer))
		err = windows.QueryFullProcessImageName(process, 0, &buffer[0], &size)
		_ = windows.CloseHandle(process)
		if err != nil {
			continue
		}
		image := windows.UTF16ToString(buffer[:size])
		for _, wanted := range images {
			if !strings.EqualFold(filepath.Base(image), filepath.Base(wanted)) {
				continue
			}
			got, errGot := fileid.FileKey(image)
			want, errWant := fileid.FileKey(wanted)
			if errGot == nil && errWant == nil && got == want {
				running = append(running, image)
			}
		}
	}
	return running
}

func TestUpgradeFinishStopsAMovedSupervisorAndRemovesItsLeftover(t *testing.T) {
	x := newUpgradeLibraryExclusion(t)
	folder := t.TempDir()
	self := testProgram(t)
	body, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	const name = "openabstractionsw.exe"
	installed := filepath.Join(folder, "tools", name)
	chatHelper := filepath.Join(folder, "integrations", "claude", name)
	foreign := filepath.Join(t.TempDir(), name)
	for _, path := range []string{installed, chatHelper, foreign} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	start := func(path, mode string) {
		cmd := exec.Command(path, "-test.run", "^TestUpgradeSupervisorHelperRestartsItsChild$")
		cmd.Env = append(os.Environ(), upgradeSupervisorHelperEnv+"="+mode)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	}
	start(installed, "supervisor")
	start(chatHelper, "child")
	start(foreign, "child")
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
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(body))
	notes := oasetup.MoveOwnedUpgradePrograms(t.Context(), tools, record, caller, ledger, oasetup.UpgradeProgramOrigins{name: {digest: {}}})
	release()
	unlock()
	if len(notes) != 0 {
		t.Fatalf("the running supervisor was not moved aside: %q", notes)
	}
	moved := filepath.Join(folder, "tools", oasetup.UpgradeProgramAsideFolder, oasetup.UpgradeAsideName(record), name)
	testwait.Until(t, "the moved supervisor and its child both running", func() bool {
		return len(upgradeProcessImagesRunning(t, moved)) >= 2
	})
	writeAsideFile(t, installed, "incoming supervisor")
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("this test needs a test deadline to derive its finish budget")
	}
	// Like the finish's minute, shortened: long enough for the removal only
	// when the close wait leaves it time.
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(time.Until(deadline)/10))
	defer cancel()
	var restartEntries []string
	waiting := oasetup.WaitForUpgradeLeftoversHook
	t.Cleanup(func() { oasetup.WaitForUpgradeLeftoversHook = waiting })
	oasetup.WaitForUpgradeLeftoversHook = func(paths []string) { restartEntries = append(restartEntries, paths...) }
	if _, _, err := oasetup.SettleUpgradeAsideBeforeRelease(ctx, x.env, "user", false, caller, true, nil, nil); err != nil {
		t.Fatalf("finish failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(folder, "tools", oasetup.UpgradeProgramAsideFolder)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the leftover stayed after its programs were stopped: %v", err)
	}
	if saved, _, err := x.env.Load("user"); err != nil || saved != nil {
		t.Fatalf("finish kept the update lock: %+v, %v", saved, err)
	}
	if got, err := ledger.Load(oasetup.UpgradeAsideName(record)); got != nil || err != nil {
		t.Fatalf("the program record stayed: %+v, %v", got, err)
	}
	if len(restartEntries) != 0 {
		t.Fatalf("a restart removal entry was written for nothing: %q", restartEntries)
	}
	if len(upgradeProcessImagesRunning(t, chatHelper)) != 1 || len(upgradeProcessImagesRunning(t, foreign)) != 1 {
		t.Fatal("finish stopped the helper of an open chat or a foreign process")
	}
}

// movedRunningFixture moves running copies of this test binary named names
// out of tools under a real exclusion and returns what the finish needs.
func movedRunningFixture(t *testing.T, names ...string) (x *testExclusion, folder string, caller oasetup.ProcessIdentity, record *oasetup.UpgradeExclusion, ledger oasetup.UpgradeProgramLedger) {
	t.Helper()
	x = newUpgradeLibraryExclusion(t)
	folder = t.TempDir()
	self := testProgram(t)
	body, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	origins := oasetup.UpgradeProgramOrigins{}
	for _, name := range names {
		installed := filepath.Join(folder, "tools", name)
		if err := os.MkdirAll(filepath.Dir(installed), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(installed, body, 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(installed, "-test.run", "^TestUpgradeSupervisorHelperRestartsItsChild$")
		cmd.Env = append(os.Environ(), upgradeSupervisorHelperEnv+"=child")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		origins[name] = map[string]struct{}{fmt.Sprintf("sha256:%x", sha256.Sum256(body)): {}}
	}
	caller = holderFor(41)
	x.alive[caller.PID] = true
	if err := x.env.Begin("user", []string{folder}, caller); err != nil {
		t.Fatal(err)
	}
	scope, unlock, err := x.env.LockScope(t.Context(), "user")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	record, _, err = x.env.Load("user")
	if err != nil || record == nil {
		t.Fatalf("read the fixture exclusion: %+v, %v", record, err)
	}
	tools, release, err := oasetup.HoldUpgradeDirectory(filepath.Join(folder, "tools"))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ledger = oasetup.UpgradeProgramLedger{Env: x.env, Scope: "user", Path: scope}
	if notes := oasetup.MoveOwnedUpgradePrograms(t.Context(), tools, record, caller, ledger, origins); len(notes) != 0 {
		t.Fatalf("the running programs were not moved aside: %q", notes)
	}
	for _, name := range names {
		writeAsideFile(t, filepath.Join(folder, "tools", name), "incoming "+name)
	}
	return x, folder, caller, record, ledger
}

func TestUpgradeFinishLeavesAMovedChatHelperAndPanelRunning(t *testing.T) {
	const helper, panel = "openabstractions-mcp.exe", "Abstraction Panel.exe"
	x, folder, caller, record, ledger := movedRunningFixture(t, helper, panel)
	aside := filepath.Join(folder, "tools", oasetup.UpgradeProgramAsideFolder, oasetup.UpgradeAsideName(record))
	if _, _, err := oasetup.SettleUpgradeAsideBeforeRelease(t.Context(), x.env, "user", false, caller, true, nil, nil); err != nil {
		t.Fatalf("finish failed: %v", err)
	}
	for _, name := range []string{helper, panel} {
		if len(upgradeProcessImagesRunning(t, filepath.Join(aside, name))) != 1 {
			t.Fatalf("finish ended the moved %s", name)
		}
	}
	if saved, _, err := x.env.Load("user"); err != nil || saved != nil {
		t.Fatalf("finish kept the update lock: %+v, %v", saved, err)
	}
	if proof, err := ledger.Load(oasetup.UpgradeAsideName(record)); err != nil || proof == nil || !proof.Committed {
		t.Fatalf("the committed record must stay for the next update: %+v, %v", proof, err)
	}
}

func TestUpgradeFinishWithAStopThatNeverEndsStillReleasesTheLock(t *testing.T) {
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("this test needs a test deadline to derive its finish budget")
	}
	x, _, caller, record, ledger := movedRunningFixture(t, oasetup.WindowlessName)
	stop := oasetup.StopMovedUpgradePrograms
	t.Cleanup(func() { oasetup.StopMovedUpgradePrograms = stop })
	var stopDeadline time.Time
	oasetup.StopMovedUpgradePrograms = func(ctx context.Context, _ []string, _ string) {
		stopDeadline, _ = ctx.Deadline()
		<-ctx.Done()
	}
	finishDeadline := time.Now().Add(time.Until(deadline) / 100)
	ctx, cancel := context.WithDeadline(t.Context(), finishDeadline)
	defer cancel()
	if _, _, err := oasetup.SettleUpgradeAsideBeforeRelease(ctx, x.env, "user", false, caller, true, nil, nil); err != nil {
		t.Fatalf("finish failed: %v", err)
	}
	if stopDeadline.IsZero() || !stopDeadline.Before(finishDeadline) {
		t.Fatalf("the stop may use the whole finish time: stop until %v, finish until %v", stopDeadline, finishDeadline)
	}
	if saved, _, err := x.env.Load("user"); err != nil || saved != nil {
		t.Fatalf("finish kept the update lock: %+v, %v", saved, err)
	}
	if proof, err := ledger.Load(oasetup.UpgradeAsideName(record)); err != nil || proof == nil || !proof.Committed {
		t.Fatalf("the committed record must stay for the next update: %+v, %v", proof, err)
	}
}

// A removal settles a committed program record an earlier update left: the
// moved program and the .openabstractions-upgrade-v2 folder go, and the
// installed program stays.
func TestRemovalSettlesEarlierProgramLeftovers(t *testing.T) {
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
	notes := oasetup.MoveOwnedUpgradePrograms(t.Context(), tools, record, caller, ledger, oasetup.UpgradeProgramOrigins{name: {digest: {}}})
	release()
	unlock()
	if len(notes) != 0 {
		t.Fatalf("the program was not moved aside: %q", notes)
	}
	writeAsideFile(t, installed, "incoming program")
	moved := filepath.Join(folder, "tools", oasetup.UpgradeProgramAsideFolder, oasetup.UpgradeAsideName(record), name)
	scanner, err := oasetup.OpenUpgradeFile(moved, windows.FILE_READ_DATA, windows.FILE_SHARE_READ)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := oasetup.SettleUpgradeAsideBeforeRelease(t.Context(), x.env, "user", false, caller, true, nil, nil); err != nil {
		t.Fatalf("finish with a held leftover failed: %v", err)
	}
	if err := scanner.Close(); err != nil {
		t.Fatal(err)
	}
	delete(x.alive, caller.PID)
	removal := holderFor(61)
	x.alive[removal.PID] = true
	if err := x.env.Begin("user", []string{folder}, removal); err != nil {
		t.Fatal(err)
	}
	if notes := oasetup.SettleProgramLeftoversForRemoval(t.Context(), x.env, "user", []string{folder}, removal); len(notes) != 0 {
		t.Fatalf("the removal did not settle the leftovers: %q", notes)
	}
	if _, err := os.Stat(filepath.Join(folder, "tools", oasetup.UpgradeProgramAsideFolder)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the aside folder stayed: %v", err)
	}
	if readAsideFile(t, installed) != "incoming program" {
		t.Fatal("the removal's settlement changed the installed program")
	}
}

func TestAnUpdateLeavesTheOpenPanelAndChatHelperRunning(t *testing.T) {
	panel, helper := oasetup.OaPanelProgramStem+".exe", "openabstractions-mcp.exe"
	vouched := oasetup.UpgradeProgramOrigins{panel: {"sha256:a": {}}, helper: {"sha256:b": {}}}
	kept := oasetup.UpgradeKeptRunning("begin-upgrade", false, true, vouched)
	if !slices.Equal(kept, []string{panel, helper}) {
		t.Fatalf("the begin step keeps %q running", kept)
	}
	if kept := oasetup.UpgradeKeptRunning("begin-removal", false, true, vouched); kept != nil {
		t.Fatalf("a removal keeps %q running", kept)
	}
	if kept := oasetup.UpgradeKeptRunning("begin-upgrade", false, false, vouched); kept != nil {
		t.Fatalf("a begin step that cannot move the files keeps %q running", kept)
	}
	opened := map[uint32]bool{}
	ops := oasetup.UpgradeCensusOps{
		List: func() ([]oasetup.UpgradeCandidate, error) {
			return []oasetup.UpgradeCandidate{{PID: 101, Name: panel}, {PID: 102, Name: helper}, {PID: 103, Name: "openabstractions.exe"}}, nil
		},
		Open: func(pid, _ uint32) (windows.Handle, error) {
			opened[pid] = true
			return 0, errors.New("stand-in")
		},
		Kept: kept,
	}
	_, _ = oasetup.CensusUpgradeProcessesContext(t.Context(), []string{t.TempDir()}, ops, nil)
	if opened[101] || opened[102] || !opened[103] {
		t.Fatalf("the update stop looked at %v", opened)
	}
}

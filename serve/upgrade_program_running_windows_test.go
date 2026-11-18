package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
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
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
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
	origins := upgradeProgramOrigins{name: {fmt.Sprintf("sha256:%x", sha256.Sum256(body)): {}}}
	if err := stageUpgradeProgram(tools, name, record, holderFor(42), ledger, origins, testAdmitUpgradeProgram); err != nil {
		t.Fatalf("the running program was not moved aside: %v", err)
	}
	writeAsideFile(t, installed, "incoming program")
	nameOfRecord := upgradeAsideName(record)
	proof, err := ledger.load(nameOfRecord)
	if err != nil || proof == nil {
		t.Fatalf("expected the program record: %+v, %v", proof, err)
	}
	if err := settleUpgradeProgramAside(tools, proof, ledger, false, testAdmitUpgradeProgram); !errors.Is(err, errUpgradeProgramsInUse) {
		t.Fatalf("commit with the earlier program running must succeed and wait for its removal, got %v", err)
	}
	if kept, err := ledger.load(nameOfRecord); err != nil || kept == nil || !kept.Committed {
		t.Fatalf("the committed record must stay for the next update: %+v, %v", kept, err)
	}
	stop()
	kept, _ := ledger.load(nameOfRecord)
	if err := settleUpgradeProgramAside(tools, kept, ledger, false, testAdmitUpgradeProgram); err != nil {
		t.Fatalf("settling after the earlier program ended: %v", err)
	}
	if readAsideFile(t, installed) != "incoming program" {
		t.Fatal("settlement changed the incoming program")
	}
	if _, err := os.Stat(filepath.Join(tools.Name(), upgradeProgramAsideFolder)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the aside folder stayed after the earlier program ended: %v", err)
	}
}

func TestUpgradeCensusCountsAProgramMovedAside(t *testing.T) {
	root := t.TempDir()
	tools, record, ledger := testUpgradeProgramAsideIn(t, filepath.Join(root, "tools"))
	const name = "openabstractionsw.exe"
	body := "earlier supervisor"
	writeAsideFile(t, filepath.Join(tools.Name(), name), body)
	origins := upgradeProgramOrigins{name: {fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body))): {}}}
	if err := stageUpgradeProgram(tools, name, record, holderFor(42), ledger, origins, testAdmitUpgradeProgram); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(tools.Name(), upgradeProgramAsideFolder, upgradeAsideName(record), name)
	if ours, err := installedUpgradeImage(moved, []string{root}); err != nil || !ours {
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
	origins := upgradeProgramOrigins{name: {fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body))): {}}}
	if err := stageUpgradeProgram(tools, name, record, holderFor(42), ledger, origins, testAdmitUpgradeProgram); err != nil {
		t.Fatal(err)
	}
	writeAsideFile(t, installed, "incoming program")
	nameOfRecord := upgradeAsideName(record)
	moved := filepath.Join(tools.Name(), upgradeProgramAsideFolder, nameOfRecord, name)
	scanner, err := openUpgradeFile(moved, windows.FILE_READ_DATA, windows.FILE_SHARE_READ)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := ledger.load(nameOfRecord)
	if err != nil || proof == nil {
		t.Fatalf("expected the program record: %+v, %v", proof, err)
	}
	if err := settleUpgradeProgramAside(tools, proof, ledger, false, testAdmitUpgradeProgram); !errors.Is(err, errUpgradeProgramsInUse) {
		t.Fatalf("a held earlier program must make the commit wait, got %v", err)
	}
	if err := checkIncomingUpgradePrograms(tools, proof, ledger.scope); err != nil {
		t.Fatalf("the incoming program was not proved in place: %v", err)
	}
	if err := scanner.Close(); err != nil {
		t.Fatal(err)
	}
	// A restart removes the scheduled file.
	if err := os.Remove(moved); err != nil {
		t.Fatal(err)
	}
	next := &upgradeExclusion{Installer: holderFor(51), Begun: record.Begun.Add(1)}
	if upgradeAsideName(next) == nameOfRecord {
		t.Fatal("a second update reuses the aside folder a restart will clear")
	}
	if notes := recoverEarlierUpgradePrograms(tools, upgradeAsideName(next), ledger, testAdmitUpgradeProgram); len(notes) != 0 {
		t.Fatalf("the next update did not settle the committed record: %v", notes)
	}
	if got, err := ledger.load(nameOfRecord); got != nil || err != nil {
		t.Fatalf("the committed record stayed: %+v, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(tools.Name(), upgradeProgramAsideFolder)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the aside folder stayed: %v", err)
	}
	if readAsideFile(t, installed) != "incoming program" {
		t.Fatal("settling changed the incoming program")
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
	if err := x.env.begin("user", []string{folder}, caller); err != nil {
		t.Fatal(err)
	}
	scope, unlock, err := x.env.lockScope(t.Context(), "user")
	if err != nil {
		t.Fatal(err)
	}
	record, _, err := x.env.load("user")
	if err != nil || record == nil {
		unlock()
		t.Fatalf("read the fixture exclusion: %+v, %v", record, err)
	}
	tools, release, err := holdUpgradeDirectory(filepath.Join(folder, "tools"))
	if err != nil {
		unlock()
		t.Fatal(err)
	}
	ledger := upgradeProgramLedger{env: x.env, scope: "user", path: scope}
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(body)))
	notes := moveOwnedUpgradePrograms(t.Context(), tools, record, caller, ledger, upgradeProgramOrigins{name: {digest: {}}})
	release()
	unlock()
	if len(notes) != 0 {
		t.Fatalf("the program was not moved aside: %q", notes)
	}
	writeAsideFile(t, installed, "incoming program")
	nameOfRecord := upgradeAsideName(record)
	moved := filepath.Join(folder, "tools", upgradeProgramAsideFolder, nameOfRecord, name)
	scanner, err := openUpgradeFile(moved, windows.FILE_READ_DATA, windows.FILE_SHARE_READ)
	if err != nil {
		t.Fatal(err)
	}
	defer scanner.Close()
	if _, _, err := settleUpgradeAsideBeforeRelease(t.Context(), x.env, "user", false, caller, true, nil, nil); err != nil {
		t.Fatalf("finish with a held leftover failed: %v", err)
	}
	if saved, _, err := x.env.load("user"); err != nil || saved != nil {
		t.Fatalf("finish kept the update lock: %+v, %v", saved, err)
	}
	if proof, err := ledger.load(nameOfRecord); err != nil || proof == nil || !proof.Committed {
		t.Fatalf("the committed record must stay for the next update: %+v, %v", proof, err)
	}
	next := holderFor(51)
	x.alive[next.PID] = true
	if err := x.env.begin("user", []string{folder}, next); err != nil {
		t.Fatalf("the next update could not take the lock: %v", err)
	}
}

const upgradeSupervisorHelperEnv = "OA_UPGRADE_SUPERVISOR_HELPER"

// TestUpgradeSupervisorHelperRestartsItsChild stands in for a supervisor: it
// keeps a child of its own image running and starts it again when it ends.
func TestUpgradeSupervisorHelperRestartsItsChild(t *testing.T) {
	switch os.Getenv(upgradeSupervisorHelperEnv) {
	case "supervisor":
		self, err := os.Executable()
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
	candidates, err := upgradeProcessSnapshot()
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
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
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
	if err := x.env.begin("user", []string{folder}, caller); err != nil {
		t.Fatal(err)
	}
	scope, unlock, err := x.env.lockScope(t.Context(), "user")
	if err != nil {
		t.Fatal(err)
	}
	record, _, err := x.env.load("user")
	if err != nil || record == nil {
		unlock()
		t.Fatalf("read the fixture exclusion: %+v, %v", record, err)
	}
	tools, release, err := holdUpgradeDirectory(filepath.Join(folder, "tools"))
	if err != nil {
		unlock()
		t.Fatal(err)
	}
	ledger := upgradeProgramLedger{env: x.env, scope: "user", path: scope}
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(body))
	notes := moveOwnedUpgradePrograms(t.Context(), tools, record, caller, ledger, upgradeProgramOrigins{name: {digest: {}}})
	release()
	unlock()
	if len(notes) != 0 {
		t.Fatalf("the running supervisor was not moved aside: %q", notes)
	}
	moved := filepath.Join(folder, "tools", upgradeProgramAsideFolder, upgradeAsideName(record), name)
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
	waiting := waitForUpgradeLeftoversHook
	t.Cleanup(func() { waitForUpgradeLeftoversHook = waiting })
	waitForUpgradeLeftoversHook = func(paths []string) { restartEntries = append(restartEntries, paths...) }
	if _, _, err := settleUpgradeAsideBeforeRelease(ctx, x.env, "user", false, caller, true, nil, nil); err != nil {
		t.Fatalf("finish failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(folder, "tools", upgradeProgramAsideFolder)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the leftover stayed after its programs were stopped: %v", err)
	}
	if saved, _, err := x.env.load("user"); err != nil || saved != nil {
		t.Fatalf("finish kept the update lock: %+v, %v", saved, err)
	}
	if got, err := ledger.load(upgradeAsideName(record)); got != nil || err != nil {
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
func movedRunningFixture(t *testing.T, names ...string) (x *testExclusion, folder string, caller processIdentity, record *upgradeExclusion, ledger upgradeProgramLedger) {
	t.Helper()
	x = newUpgradeLibraryExclusion(t)
	folder = t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	origins := upgradeProgramOrigins{}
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
	if err := x.env.begin("user", []string{folder}, caller); err != nil {
		t.Fatal(err)
	}
	scope, unlock, err := x.env.lockScope(t.Context(), "user")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	record, _, err = x.env.load("user")
	if err != nil || record == nil {
		t.Fatalf("read the fixture exclusion: %+v, %v", record, err)
	}
	tools, release, err := holdUpgradeDirectory(filepath.Join(folder, "tools"))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ledger = upgradeProgramLedger{env: x.env, scope: "user", path: scope}
	if notes := moveOwnedUpgradePrograms(t.Context(), tools, record, caller, ledger, origins); len(notes) != 0 {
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
	aside := filepath.Join(folder, "tools", upgradeProgramAsideFolder, upgradeAsideName(record))
	if _, _, err := settleUpgradeAsideBeforeRelease(t.Context(), x.env, "user", false, caller, true, nil, nil); err != nil {
		t.Fatalf("finish failed: %v", err)
	}
	for _, name := range []string{helper, panel} {
		if len(upgradeProcessImagesRunning(t, filepath.Join(aside, name))) != 1 {
			t.Fatalf("finish ended the moved %s", name)
		}
	}
	if saved, _, err := x.env.load("user"); err != nil || saved != nil {
		t.Fatalf("finish kept the update lock: %+v, %v", saved, err)
	}
	if proof, err := ledger.load(upgradeAsideName(record)); err != nil || proof == nil || !proof.Committed {
		t.Fatalf("the committed record must stay for the next update: %+v, %v", proof, err)
	}
}

func TestUpgradeFinishWithAStopThatNeverEndsStillReleasesTheLock(t *testing.T) {
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("this test needs a test deadline to derive its finish budget")
	}
	x, _, caller, record, ledger := movedRunningFixture(t, windowlessName)
	stop := stopMovedUpgradePrograms
	t.Cleanup(func() { stopMovedUpgradePrograms = stop })
	var stopDeadline time.Time
	stopMovedUpgradePrograms = func(ctx context.Context, _ []string, _ string) {
		stopDeadline, _ = ctx.Deadline()
		<-ctx.Done()
	}
	finishDeadline := time.Now().Add(time.Until(deadline) / 100)
	ctx, cancel := context.WithDeadline(t.Context(), finishDeadline)
	defer cancel()
	if _, _, err := settleUpgradeAsideBeforeRelease(ctx, x.env, "user", false, caller, true, nil, nil); err != nil {
		t.Fatalf("finish failed: %v", err)
	}
	if stopDeadline.IsZero() || !stopDeadline.Before(finishDeadline) {
		t.Fatalf("the stop may use the whole finish time: stop until %v, finish until %v", stopDeadline, finishDeadline)
	}
	if saved, _, err := x.env.load("user"); err != nil || saved != nil {
		t.Fatalf("finish kept the update lock: %+v, %v", saved, err)
	}
	if proof, err := ledger.load(upgradeAsideName(record)); err != nil || proof == nil || !proof.Committed {
		t.Fatalf("the committed record must stay for the next update: %+v, %v", proof, err)
	}
}

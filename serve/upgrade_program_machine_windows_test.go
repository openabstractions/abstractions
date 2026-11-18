//go:build windows && oa_machinetest

package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// These tests run the program move in machine scope under C:\Program Files.
// They need an elevated administrator or SYSTEM and fail when they lack one.
// Build: go test -c -tags oa_machinetest -o machine-aside.test.exe ./serve
// Run:   machine-aside.test.exe -test.run "^TestMachineProgramAside" -test.v
// The test binary itself is installed as the running openabstractions.exe.

func requireMachineElevation(t *testing.T) {
	t.Helper()
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Fatal("NOT ELEVATED: this machine-scope test must run as an elevated administrator or SYSTEM; it proves nothing otherwise")
	}
}

type machineAsideFixture struct {
	tools   *os.File
	record  *upgradeExclusion
	ledger  upgradeProgramLedger
	origins upgradeProgramOrigins
	path    string
	body    []byte
}

func newMachineAsideFixture(t *testing.T) *machineAsideFixture {
	t.Helper()
	requireMachineElevation(t)
	programFiles := os.Getenv("ProgramW6432")
	if programFiles == "" {
		programFiles = os.Getenv("ProgramFiles")
	}
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(programFiles, "OpenAbstractions-machine-aside-test-"+hex.EncodeToString(suffix[:]))
	toolsPath := filepath.Join(home, "tools")
	if err := os.MkdirAll(toolsPath, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(home); err != nil {
			t.Logf("test folder %s left: %v", home, err)
		}
	})
	source, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(toolsPath, "openabstractions.exe")
	if err := os.WriteFile(installed, body, 0o755); err != nil {
		t.Fatal(err)
	}
	tools, release, err := holdUpgradeDirectory(toolsPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	x := newUpgradeLibraryExclusion(t)
	path, unlock, err := x.env.lockScope(t.Context(), "machine")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unlock)
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(body))
	return &machineAsideFixture{
		tools:   tools,
		record:  &upgradeExclusion{Installer: holderFor(41), Begun: x.env.now()},
		ledger:  upgradeProgramLedger{env: x.env, scope: "machine", path: path},
		origins: upgradeProgramOrigins{"openabstractions.exe": {digest: {}}},
		path:    installed,
		body:    body,
	}
}

func (f *machineAsideFixture) stage(t *testing.T) string {
	t.Helper()
	if err := stageUpgradeProgram(f.tools, "openabstractions.exe", f.record, holderFor(42), f.ledger, f.origins, testAdmitUpgradeProgram); err != nil {
		t.Fatalf("machine-scope move of a running program refused: %v", err)
	}
	aside := filepath.Join(f.tools.Name(), upgradeProgramAsideFolder, upgradeAsideName(f.record), "openabstractions.exe")
	if _, err := os.Stat(f.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the installed name is still taken after the move: %v", err)
	}
	if _, err := os.Stat(aside); err != nil {
		t.Fatalf("the moved program is not in its aside folder: %v", err)
	}
	return aside
}

func TestMachineProgramAsideCommitsAfterTheProgramEnds(t *testing.T) {
	f := newMachineAsideFixture(t)
	scheduled := removeUpgradeLibraryAtRestart
	t.Cleanup(func() { removeUpgradeLibraryAtRestart = scheduled })
	var restartEntries []string
	removeUpgradeLibraryAtRestart = func(path string) error {
		restartEntries = append(restartEntries, path)
		return nil
	}
	stop := startUpgradeAsideProgram(t, f.path)
	f.stage(t)
	if err := os.WriteFile(f.path, []byte("incoming program"), 0o755); err != nil {
		t.Fatalf("the incoming program could not take the free name: %v", err)
	}
	proof, err := f.ledger.load(upgradeAsideName(f.record))
	if err != nil || proof == nil {
		t.Fatalf("expected the program record: %+v, %v", proof, err)
	}
	if err := settleUpgradeProgramAside(f.tools, proof, f.ledger, false, testAdmitUpgradeProgram); err != nil &&
		!errors.Is(err, errUpgradeProgramsInUse) {
		t.Fatalf("commit while the earlier program runs failed: %v", err)
	}
	stop()
	if proof, err = f.ledger.load(upgradeAsideName(f.record)); err == nil && proof != nil {
		if err := settleUpgradeProgramAside(f.tools, proof, f.ledger, false, testAdmitUpgradeProgram); err != nil {
			t.Fatalf("commit after the earlier program ended: %v", err)
		}
	}
	if len(restartEntries) != 0 {
		t.Fatalf("settling wrote restart removal entries: %q", restartEntries)
	}
	if got, _ := os.ReadFile(f.path); string(got) != "incoming program" {
		t.Fatal("commit changed the incoming program")
	}
	if _, err := os.Stat(filepath.Join(f.tools.Name(), upgradeProgramAsideFolder)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the aside folder stayed after the earlier program ended: %v", err)
	}
	if got, err := f.ledger.load(upgradeAsideName(f.record)); got != nil || err != nil {
		t.Fatalf("the program record was not retired: %+v, %v", got, err)
	}
}

func TestMachineProgramAsideRollbackRestoresTheRunningProgram(t *testing.T) {
	f := newMachineAsideFixture(t)
	startUpgradeAsideProgram(t, f.path)
	f.stage(t)
	proof, err := f.ledger.load(upgradeAsideName(f.record))
	if err != nil || proof == nil {
		t.Fatalf("expected the program record: %+v, %v", proof, err)
	}
	if err := settleUpgradeProgramAside(f.tools, proof, f.ledger, true, testAdmitUpgradeProgram); err != nil {
		t.Fatalf("rollback of a running program: %v", err)
	}
	got, err := os.ReadFile(f.path)
	if err != nil || string(got) != string(f.body) {
		t.Fatalf("rollback did not put the earlier program back: %v", err)
	}
	if got, err := f.ledger.load(upgradeAsideName(f.record)); got != nil || err != nil {
		t.Fatalf("the program record was not retired: %+v, %v", got, err)
	}
}

// A power cut after the move and before the copy leaves no console program in
// tools. The next update checks the folder itself and puts the program back.
func TestMachineProgramAsidePowerCutIsRepairedByTheNextUpdate(t *testing.T) {
	f := newMachineAsideFixture(t)
	f.stage(t)
	if err := checkMachineUpgradeTools(f.tools); err != nil {
		t.Fatalf("the next update refused the tools folder without its console program: %v", err)
	}
	next := &upgradeExclusion{Installer: holderFor(51), Begun: f.ledger.env.now()}
	notes := recoverEarlierUpgradePrograms(f.tools, upgradeAsideName(next), f.ledger, testAdmitUpgradeProgram)
	if len(notes) != 0 {
		t.Fatalf("the next update did not repair the interrupted move: %v", notes)
	}
	got, err := os.ReadFile(f.path)
	if err != nil || string(got) != string(f.body) {
		t.Fatalf("the earlier program is not back at its installed name: %v", err)
	}
}

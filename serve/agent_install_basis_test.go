package main

import (
	"encoding/json"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// installBasisRun registers "agent" from <root>\agent\agent.exe, an
// integration folder under the machine root, or under the account root when
// machine is false.
func installBasisRun(t *testing.T, machine bool) (*selfRegisteredRun, string) {
	t.Helper()
	run := agent1478Fixture(t)
	root := t.TempDir()
	folder := filepath.Join(root, "agent")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(folder, "agent.exe")
	if err := os.WriteFile(program, []byte("agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	agent1478Register(t, run, "agent", program)
	machineRoot, accountRoot, check, placement := oasetup.IntegrationMachineRoot, oasetup.IntegrationAccountRoot, integrationMachineCheck, machinePlacementCheck
	t.Cleanup(func() {
		oasetup.IntegrationMachineRoot, oasetup.IntegrationAccountRoot, integrationMachineCheck, machinePlacementCheck = machineRoot, accountRoot, check, placement
	})
	if machine {
		oasetup.IntegrationMachineRoot, oasetup.IntegrationAccountRoot = func() string { return root }, func() string { return "" }
	} else {
		oasetup.IntegrationMachineRoot, oasetup.IntegrationAccountRoot = func() string { return "" }, func() string { return root }
	}
	// The temporary root stands for the administrator-only folder.
	integrationMachineCheck = func(string) error { return nil }
	machinePlacementCheck = func(string) error { return nil }
	return run, folder
}

func writeConnectJSON(t *testing.T, folder string, record map[string]any) {
	t.Helper()
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, oasetup.IntegrationInstallFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func installMark(run *selfRegisteredRun) selfMark {
	run.d.mu.Lock()
	defer run.d.mu.Unlock()
	return run.d.unconfirmed["agent"]
}

// The account that ran the installer is connected with the install basis
// and no question. Under the machine root installed_by names it; under the
// account root the record is the account's own.
func TestInstallEnrollsTheInstallingAccount(t *testing.T) {
	cases := map[string]struct {
		machine bool
		record  func(*selfRegisteredRun) map[string]any
	}{
		"machine root": {true, func(run *selfRegisteredRun) map[string]any {
			return map[string]any{"format": 3, "install": "A", "installed_by": run.d.owner}
		}},
		"account root": {false, func(run *selfRegisteredRun) map[string]any {
			return map[string]any{"format": 3, "install": "A"}
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			run, folder := installBasisRun(t, c.machine)
			writeConnectJSON(t, folder, c.record(run))
			got := run.d.enrollInstall(run.ctx, "agent", "A", "")
			if got.Outcome != applications.OutcomeApplied || got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
				t.Fatalf("install enrollment: %+v", got)
			}
			m := installMark(run)
			if m.Agent.basis() != agentBasisInstall || m.Agent.Install != "A" || m.Question != "" || !m.validAgent() {
				t.Fatalf("the mark: %+v %+v", m, m.Agent)
			}
			if ok, err := run.d.agentEvidence(m); !ok || err != nil {
				t.Fatalf("the install's evidence: %v %v", ok, err)
			}
			if pending := run.f.a.book.List(true); len(pending) != 0 {
				t.Fatalf("installing asked %d questions", len(pending))
			}
		})
	}
}

// Another account's install, an IT tool's install and an account-root
// folder without connect.json connect nothing here: the app reads Not
// turned on yet.
func TestOnlyTheInstallingAccountConnects(t *testing.T) {
	cases := map[string]struct {
		machine bool
		record  map[string]any
	}{
		"another account":           {true, map[string]any{"format": 3, "install": "A", "installed_by": "S-1-5-21-1-2-3-4242"}},
		"an IT tool":                {true, map[string]any{"format": 3, "install": "A"}},
		"account root with no file": {false, nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			run, folder := installBasisRun(t, c.machine)
			if c.record != nil {
				writeConnectJSON(t, folder, c.record)
			}
			_ = run.d.enrollInstall(run.ctx, "agent", "A", "")
			if m := installMark(run); m.Agent != nil && m.Agent.State == "enrolled" {
				t.Fatalf("enrolled without this account's install: %+v", m.Agent)
			}
		})
	}
}

func machineInstall(run *selfRegisteredRun, install string) map[string]any {
	return map[string]any{"format": 3, "install": install, "installed_by": run.d.owner}
}

// Turn off ends the enrollment whatever act it rests on.
func TestTurnOffClearsTheMarkWhateverItsBasis(t *testing.T) {
	for _, basis := range []string{agentBasisInstall, agentBasisTurnOn} {
		t.Run(basis, func(t *testing.T) {
			run, folder := installBasisRun(t, true)
			var got applications.AgentEnrollmentResult
			if basis == agentBasisInstall {
				writeConnectJSON(t, folder, machineInstall(run, "A"))
				got = run.d.enrollInstall(run.ctx, "agent", "A", "")
			} else {
				got = run.d.enrollByTurnOn(run.ctx, run.f.panel, "agent", "", placeTurnOn{}, func() error { return nil })
			}
			if got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
				t.Fatalf("enrollment: %+v", got)
			}
			m := installMark(run)
			if err := run.d.endEnrollmentForProgram(run.ctx, m.Program); err != nil {
				t.Fatal(err)
			}
			if after := installMark(run); after.Agent == nil || after.Agent.State != "none" {
				t.Fatalf("Turn off left the %s enrollment: %+v", basis, after.Agent)
			}
		})
	}
}

// A reinstall writes a new install id. The enrollment of the old id no
// longer has evidence, and discovery of that one app records the new id
// for the account that ran the installer.
func TestReinstallRechecksBeforeRefusing(t *testing.T) {
	run, folder := installBasisRun(t, true)
	writeConnectJSON(t, folder, machineInstall(run, "A"))
	if got := run.d.enrollInstall(run.ctx, "agent", "A", ""); got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
		t.Fatalf("install: %+v", got)
	}
	writeConnectJSON(t, folder, machineInstall(run, "B"))
	if ok, _ := run.d.agentEvidence(installMark(run)); ok {
		t.Fatal("the old install still has evidence after the reinstall")
	}
	if !run.d.enrollReinstalled(run.ctx, "agent") {
		t.Fatal("discovery of the reinstalled app did not enroll it")
	}
	if m := installMark(run); m.Agent.basis() != agentBasisInstall || m.Agent.Install != "B" {
		t.Fatalf("the mark after the reinstall: %+v", m.Agent)
	}
	if pending := run.f.a.book.List(true); len(pending) != 0 {
		t.Fatalf("the reinstall asked %d questions", len(pending))
	}
}

// An update or a repair keeps the install id, and the maintenance capture
// an update rests on carries the install basis.
func TestUpgradeKeepsTheInstallBasis(t *testing.T) {
	run, folder := installBasisRun(t, true)
	writeConnectJSON(t, folder, machineInstall(run, "A"))
	if got := run.d.enrollInstall(run.ctx, "agent", "A", ""); got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
		t.Fatalf("install: %+v", got)
	}
	m := installMark(run)
	captured, err := run.d.captureAgentMaintenance(run.ctx, "agent", m.RegistrationRevision)
	if err != nil || captured == nil {
		t.Fatalf("capture: %+v %v", captured, err)
	}
	if captured.basis() != agentBasisInstall || captured.Install != "A" || captured.Question != "" || !captured.Kept.validFor(agentBasisInstall) {
		t.Fatalf("the capture: %+v", captured)
	}
	if !installEvidence(m.Program, captured.Install, run.d.owner) {
		t.Fatal("a repair that keeps connect.json loses the install's evidence")
	}
}

// A takeover note whose mark rests on the person's install carries while
// that install's record still proves it, and is dropped once it does not.
func TestTakeoverNoteCarriesAnInstallBasisMark(t *testing.T) {
	run, folder := installBasisRun(t, true)
	writeConnectJSON(t, folder, machineInstall(run, "A"))
	if got := run.d.enrollInstall(run.ctx, "agent", "A", ""); got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
		t.Fatalf("install enrollment: %+v", got)
	}
	m := installMark(run)
	note := takeoverNote{Account: run.d.owner, Program: `C:\OA\agent.exe`, Mark: m}
	if cause, held := run.d.takeoverNoteRefusal(note); cause != "" || held {
		t.Fatalf("an install-basis note was refused: %q held %v", cause, held)
	}
	// Another install replaces the record the mark rests on.
	writeConnectJSON(t, folder, machineInstall(run, "B"))
	if cause, held := run.d.takeoverNoteRefusal(note); cause == "" || held {
		t.Fatalf("a note whose install was replaced carried: %q held %v", cause, held)
	}
}

// Setup's chain writes a record without installed_by over an earlier copy of
// the helper. It changes nobody's connection: an app the person never turned
// on, or whose settings entry the person took out, stays off; an app
// connected before stays connected; an app turned off stays off. The
// person's own install of the package connects without a Turn on.
func TestAChainInstallChangesNobodysConnection(t *testing.T) {
	chain := map[string]any{"format": 3, "install": "A"}
	enrolled := func(run *selfRegisteredRun) bool {
		m := installMark(run)
		return m.Agent != nil && m.Agent.State == "enrolled"
	}
	turnOn := func(t *testing.T, run *selfRegisteredRun) {
		got := run.d.enrollByTurnOn(run.ctx, run.f.panel, "agent", "", placeTurnOn{}, func() error { return nil })
		if got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
			t.Fatalf("Turn on: %+v", got)
		}
	}
	t.Run("never connected", func(t *testing.T) {
		run, folder := installBasisRun(t, true)
		writeConnectJSON(t, folder, chain)
		_ = run.d.enrollInstall(run.ctx, "agent", "A", "")
		_ = run.d.enrollReinstalled(run.ctx, "agent")
		if enrolled(run) {
			t.Fatalf("a chain install connected the app: %+v", installMark(run).Agent)
		}
	})
	t.Run("connected before", func(t *testing.T) {
		run, folder := installBasisRun(t, true)
		turnOn(t, run)
		writeConnectJSON(t, folder, chain)
		_ = run.d.enrollReinstalled(run.ctx, "agent")
		m := installMark(run)
		if !enrolled(run) || m.Agent.basis() != agentBasisTurnOn {
			t.Fatalf("a chain install changed the connection: %+v", m.Agent)
		}
		if ok, err := run.d.agentEvidence(m); !ok || err != nil {
			t.Fatalf("the Turn on lost its evidence: %v %v", ok, err)
		}
	})
	t.Run("turned off", func(t *testing.T) {
		run, folder := installBasisRun(t, true)
		turnOn(t, run)
		if err := run.d.endEnrollmentForProgram(run.ctx, installMark(run).Program); err != nil {
			t.Fatal(err)
		}
		writeConnectJSON(t, folder, chain)
		_ = run.d.enrollInstall(run.ctx, "agent", "A", "")
		_ = run.d.enrollReinstalled(run.ctx, "agent")
		if enrolled(run) {
			t.Fatalf("a chain install turned the app on again: %+v", installMark(run).Agent)
		}
	})
	t.Run("the person's own install", func(t *testing.T) {
		run, folder := installBasisRun(t, true)
		writeConnectJSON(t, folder, machineInstall(run, "A"))
		got := run.d.enrollInstall(run.ctx, "agent", "A", "")
		if got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
			t.Fatalf("the person's own install: %+v", got)
		}
		if pending := run.f.a.book.List(true); len(pending) != 0 {
			t.Fatalf("the person's own install asked %d questions", len(pending))
		}
	})
}

// The per-user package's record, as its install writes it in the account's
// integrations root (format 3, the helper's program and an install id, no
// installed_by), connects this account with no question. A record there that
// names an installing account is no per-user package's and connects nothing.
func TestAccountInstallConnectsWithoutAdministrator(t *testing.T) {
	run, folder := installBasisRun(t, false)
	program := filepath.Join(folder, "agent.exe")
	writeConnectJSON(t, folder, map[string]any{"format": 3, "program": program, "install": "A"})
	got := run.d.enrollInstall(run.ctx, "agent", "A", "")
	if got.Outcome != applications.OutcomeApplied || got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
		t.Fatalf("the per-user install's enrollment: %+v", got)
	}
	if pending := run.f.a.book.List(true); len(pending) != 0 {
		t.Fatalf("the per-user install asked %d questions", len(pending))
	}

	other, otherFolder := installBasisRun(t, false)
	writeConnectJSON(t, otherFolder, map[string]any{"format": 3, "program": filepath.Join(otherFolder, "agent.exe"), "install": "A", "installed_by": other.d.owner})
	_ = other.d.enrollInstall(other.ctx, "agent", "A", "")
	if m := installMark(other); m.Agent != nil && m.Agent.State == "enrolled" {
		t.Fatalf("an account-root record naming an installing account enrolled: %+v", m.Agent)
	}
}

// A reinstall ends the app's reconnecting chats only when its connect.json
// names another account; a record that names no account, or none at all,
// leaves them waiting.
func TestOnlyAnotherAccountsReinstallEndsTheChats(t *testing.T) {
	run, folder := installBasisRun(t, true)
	if run.d.reinstallNamesAnotherAccount("agent") {
		t.Fatal("a missing record names another account")
	}
	writeConnectJSON(t, folder, map[string]any{"format": 3, "install": "A"})
	if run.d.reinstallNamesAnotherAccount("agent") {
		t.Fatal("a record without installed_by names another account")
	}
	writeConnectJSON(t, folder, machineInstall(run, "B"))
	if run.d.reinstallNamesAnotherAccount("agent") {
		t.Fatal("this account's install names another account")
	}
	writeConnectJSON(t, folder, map[string]any{"format": 3, "install": "C", "installed_by": "S-1-5-21-0-0-0-4242"})
	if !run.d.reinstallNamesAnotherAccount("agent") {
		t.Fatal("another account's install ends nothing")
	}
}

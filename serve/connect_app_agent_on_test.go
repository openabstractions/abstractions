package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// agentConnectRun is connectAppRun for an integration whose kept Panel
// manifest declares an agent section.
func agentConnectRun(t *testing.T, settings string) (*removalRun, *applicationsHost, *standInIntegration) {
	t.Helper()
	run, host, stand := connectAppRun(t, settings)
	panel := registrationwire.EncodePanelManifest(&registrationwire.PanelManifest{Name: "oa-codex-integration",
		Panel: &registrationwire.PanelDeclaration{Sections: []registrationwire.PanelSection{{ID: "assistant", Title: "Assistant", Kind: registrationwire.PanelSectionKindAgent}}}})
	run.d.mu.Lock()
	f := run.d.v3.files["oa-codex-integration"]
	f.Panel = panel
	run.d.v3.files["oa-codex-integration"] = f
	run.d.mu.Unlock()
	if !run.d.declaresAgentSection(t.Context(), "oa-codex-integration") {
		t.Fatal("the fixture declares no agent section")
	}
	return run, host, stand
}

func writeEnrollment(t *testing.T, run *removalRun, name string) {
	t.Helper()
	raw, err := json.Marshal(map[string]registrationEnrollment{name: {RegistrationRevision: "r1", Program: `C:\x.exe`, Account: run.d.owner, Basis: agentBasisInstall}})
	if err != nil {
		t.Fatal(err)
	}
	if err := cas.ChangeLimitContext(t.Context(), filepath.Join(run.d.dir, registrationEnrollmentFile), registrationEnrollmentLimit, func([]byte) ([]byte, error) { return raw, nil }); err != nil {
		t.Fatal(err)
	}
}

// An agent app with no enrollment in this account is off: the start check
// leaves its settings alone and writes no record, and its row reads "Not
// turned on yet", also when a record that says Turn on was written without
// a person. An enrolled agent app, as an account updated from an earlier
// release keeps it, is repaired and reads connected.
func TestStartCheckLeavesAnAgentAppThatIsNotOnAlone(t *testing.T) {
	other := `C:\Program Files\Codex\resources\mcp.exe`
	run, host, stand := agentConnectRun(t, other)
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if stand.updates != 0 || stand.settings != other {
		t.Fatalf("the start check wrote the settings of an app that is not on: %d updates", stand.updates)
	}
	if records, _ := run.d.connections.read(); len(records) != 0 {
		t.Fatalf("the start check wrote a record for an app that is not on: %+v", records)
	}
	if row := connectionRowOf(t, run); row.State != applications.ConnectionStateNotTurnedOn {
		t.Fatalf("row of an app that is not on: %+v", row)
	}
	run.d.connections.update("oa-codex-integration", func(r *appConnection) {
		*r = appConnection{Checked: true, Connected: true, By: applications.ConnectedByTurnOn, HasBy: true}
	})
	if row := connectionRowOf(t, run); row.State != applications.ConnectionStateNotTurnedOn {
		t.Fatalf("a Turn on record without an enrollment reads %+v", row)
	}
	writeEnrollment(t, run, "oa-codex-integration")
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if row := connectionRowOf(t, run); stand.updates != 1 || row.State != applications.ConnectionStateConnected {
		t.Fatalf("an enrolled app after the start check: %d updates, row %+v", stand.updates, row)
	}
}

// upgradeMark is the enrolled agent mark an account of an earlier release
// keeps in self-registered.json, with every field a kept record holds.
func upgradeMark(run *removalRun) selfMark {
	return selfMark{Kind: "agent", RegistrationRevision: strings.Repeat("ab", 24), Program: run.program,
		ProgramKey: "file-key",
		Agent:      &applicationAgentMark{State: "enrolled", Account: run.d.owner, Binding: strings.Repeat("cd", 32), Basis: agentBasisInstall, Install: "install-1", AnsweredMs: time.Now().UnixMilli()}}
}

// questionMark is the enrolled agent mark 0.9.0 (5cb45882b3) writes: the
// person's answer to its question, with no install basis.
func questionMark(run *removalRun) selfMark {
	return selfMark{Kind: "agent", RegistrationRevision: strings.Repeat("ab", 24), Program: run.program,
		ProgramKey: "file-key", Question: "question-1",
		Agent: &applicationAgentMark{State: "enrolled", Account: run.d.owner, Binding: strings.Repeat("cd", 32), AnsweredBy: asks.AnsweredByOperator, AnsweredMs: time.Now().UnixMilli()}}
}

// After an update the new runtime's start reads the records an earlier
// release left on disk and projects their enrollments: an account of 0.9.0
// with self marks only, and one of 0.9.1 preview 4 with both records. The
// app's settings no longer start its helper; the start check repairs them,
// the row reads Connected, and no question is asked.
func TestAnUpdatedAccountKeepsItsAgentAppConnected(t *testing.T) {
	for _, c := range []struct {
		name         string
		registration bool
		mark         func(*removalRun) selfMark
	}{{"0.9.0 self marks only", false, questionMark}, {"0.9.1 preview 4 both records", true, upgradeMark}} {
		t.Run(c.name, func(t *testing.T) {
			other := `C:\Program Files\Codex\resources\mcp.exe`
			run, host, stand := agentConnectRun(t, other)
			if c.registration {
				writeEnrollment(t, run, "oa-codex-integration")
			} else if err := os.Remove(filepath.Join(run.d.dir, registrationEnrollmentFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			path := filepath.Join(run.d.dir, selfRegisteredFile)
			if err := cas.ChangeLimitContext(t.Context(), path, 600<<10, func(current []byte) ([]byte, error) {
				marks := map[string]json.RawMessage{}
				if current != nil {
					if err := json.Unmarshal(current, &marks); err != nil {
						return nil, err
					}
				}
				mark, err := json.Marshal(c.mark(run))
				if err != nil {
					return nil, err
				}
				marks["oa-codex-integration"] = mark
				return json.Marshal(marks)
			}); err != nil {
				t.Fatal(err)
			}
			asked := run.questionCount()
			// The start: the self marks as read from disk, then the
			// projection of their enrollments.
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			view := run.d.viewMarks(t.Context(), raw)
			run.d.mu.Lock()
			run.d.unconfirmed = view.marks
			run.d.mu.Unlock()
			run.d.repairRegistrationEnrollments(t.Context())
			if enrolled, _ := run.d.readRegistrationEnrollments(t.Context()); enrolled["oa-codex-integration"] == (registrationEnrollment{}) {
				t.Fatal("the start left no registration enrollment")
			}
			host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
			if row := connectionRowOf(t, run); stand.updates != 1 || stand.settings != stand.helper || row.State != applications.ConnectionStateConnected {
				t.Fatalf("after the update: %d settings writes, settings %q, row %+v", stand.updates, stand.settings, row)
			}
			if n := run.questionCount(); n != asked {
				t.Fatalf("the update asked %d questions", n-asked)
			}
		})
	}
}

// An account of 0.9.1 preview 4 whose only record is the Turn on a faulty
// start check wrote reads "Not turned on yet", and every later start check
// leaves its settings as they are.
func TestAFaultMadeTurnOnStaysNotTurnedOn(t *testing.T) {
	other := `C:\Program Files\Codex\resources\mcp.exe`
	run, host, stand := agentConnectRun(t, other)
	run.d.connections.update("oa-codex-integration", func(r *appConnection) {
		*r = appConnection{Checked: true, Connected: true, By: applications.ConnectedByTurnOn, HasBy: true}
	})
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if row := connectionRowOf(t, run); stand.updates != 0 || stand.settings != other || row.State != applications.ConnectionStateNotTurnedOn {
		t.Fatalf("a fault-made Turn on: %d settings writes, row %+v", stand.updates, row)
	}
}

// An agent app whose enrollments do not read keeps the row its record gives:
// with no record it does not read "Connecting".
func TestUnreadableEnrollmentsDoNotShowConnecting(t *testing.T) {
	run, _, _ := agentConnectRun(t, `C:\Program Files\Codex\resources\mcp.exe`)
	if err := cas.ChangeLimitContext(t.Context(), filepath.Join(run.d.dir, registrationEnrollmentFile), registrationEnrollmentLimit, func([]byte) ([]byte, error) { return []byte("{"), nil }); err != nil {
		t.Fatal(err)
	}
	if row := connectionRowOf(t, run); row.State == applications.ConnectionStateConnecting {
		t.Fatalf("an app whose enrollments do not read: %+v", row)
	}
}

//go:build oa_identitytest

package main

import (
	"bytes"
	"errors"
	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"maps"
	"path/filepath"
	"testing"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

const linuxPanelApp = "linux-panel-helper"

func linuxPanelDocuments() (app, panel []byte) {
	app = []byte(`{"version":"applications@3","name":"` + linuxPanelApp + `","title":"Linux panel helper","description":"A helper that declares wake.",
"offers":{"version":"appmodel@1","commands":[{"name":"connection.update","class":"edit"}]},
"host":{"arguments":["--oa-instance"],"readiness_deadline_ms":15000},"script_host":false,"requests":[],
"network":{"hosts":[]},"needs":{"files":[],"models":[]},"purpose":"",
"verbs":[{"name":"wake","class":"send","input_schema":{"type":"object","properties":{"context":{"type":"string"},"pointer":{"type":"string"}},"required":["context","pointer"],"additionalProperties":false}}]}`)
	panel = []byte(`{"name":"` + linuxPanelApp + `","panel":{"sections":[{"id":"assistant","title":"Assistant","kind":"agent"}]},"wake":{"limits_host_tools":true}}`)
	return app, panel
}

// linuxPanelRun is a runtime with the production applications@3 decoder and
// a program under the home folder that declares linuxPanelApp.
func linuxPanelRun(t *testing.T, signer *identity.IdentityTestSigner, withPanel bool) (*selfRegisteredRun, rwire.Subject, string) {
	t.Helper()
	run := newSelfRegisteredRun(t)
	if err := run.d.attachApplicationV3(run.ctx, unsignedLinuxDecoder); err != nil {
		t.Fatal(err)
	}
	program := oasetup.LinuxSignedProgram(t, signer)
	app, panel := linuxPanelDocuments()
	oasetup.WriteSignedBeside(t, program, oasetup.ApplicationManifestBeside, app, signer)
	if withPanel {
		oasetup.WriteSignedBeside(t, program, oasetup.PanelManifestBeside, panel, signer)
	}
	return run, rwire.Subject{Account: run.f.answerer.Account, Program: identity.NormalizeSubjectProgram(program)}, program
}

func unsignedLinuxDecoder(raw []byte, program string, held *oasetup.HeldApplicationManifest) (legacy.ApplicationDescriptor, string, error) {
	return (&applicationV3Gateway{}).decoder(raw, program, held)
}

func registerLinuxPanel(t *testing.T, run *selfRegisteredRun, subject rwire.Subject, program string) {
	t.Helper()
	if out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, ""); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("registration: %+v", out)
	}
	keepIfWaiting(t, run.f, run.d, linuxPanelApp)
	waitDirectory(t, run.d, func() bool {
		run.d.mu.Lock()
		defer run.d.mu.Unlock()
		return run.d.v3.entries[linuxPanelApp].State == "enabled"
	})
}

func keptLinuxPanel(run *selfRegisteredRun) []byte {
	run.d.mu.Lock()
	defer run.d.mu.Unlock()
	return run.d.v3.files[linuxPanelApp].Panel
}

// TestLinuxPanelManifestBesideSignedProgramDeclaresWake: a program signed by
// the runtime's own developer certificate, with a signed Panel manifest
// beside it, registers with that Panel manifest kept. Its wake declaration
// stands with the runtime's proof, and the limited wake turns on.
func TestLinuxPanelManifestBesideSignedProgramDeclaresWake(t *testing.T) {
	signer := oasetup.ListedLinuxSigner(t)
	oasetup.AsRuntime(t, oasetup.LinuxSignedProgram(t, &signer))
	run, subject, program := linuxPanelRun(t, &signer, true)
	registerLinuxPanel(t, run, subject, program)
	_, panel := linuxPanelDocuments()
	if !bytes.Equal(keptLinuxPanel(run), panel) {
		t.Fatalf("kept Panel manifest %q", keptLinuxPanel(run))
	}
	declared, found := run.d.keptIntegrationWake(run.ctx, linuxPanelApp)
	if !found || declared.panel == nil || declared.panel.Wake == nil || !declared.proven {
		t.Fatalf("kept wake declaration %+v, found %v: want it declared and proven", declared, found)
	}
}

// TestLinuxUpdateAddingPanelManifestKeepsWithoutQuestion: an update of a
// signed program that adds only its Panel manifest is registered again by
// discovery, and the new Panel manifest is kept without a question.
func TestLinuxUpdateAddingPanelManifestKeepsWithoutQuestion(t *testing.T) {
	signer := oasetup.ListedLinuxSigner(t)
	run, subject, program := linuxPanelRun(t, &signer, false)
	registerLinuxPanel(t, run, subject, program)
	if kept := keptLinuxPanel(run); kept != nil {
		t.Fatalf("kept Panel manifest before the update %q", kept)
	}
	_, panel := linuxPanelDocuments()
	oasetup.WriteSignedBeside(t, program, oasetup.PanelManifestBeside, panel, &signer)
	run.d.followReplacedIntegration(run.ctx, oasetup.IntegrationFound{Folder: filepath.Join(filepath.Dir(program), linuxPanelApp)}, program)
	waitDirectory(t, run.d, func() bool { return bytes.Equal(keptLinuxPanel(run), panel) })
	if _, mark, waiting := (&selfRegisteredQuestions{d: run.d}).selfEntry(linuxPanelApp); waiting || mark.Question != "" {
		t.Fatalf("the update asked a question: waiting %v, mark %+v", waiting, mark)
	}
}

// linuxPanelChange is one changed document beside the program.
type linuxPanelChange struct {
	name, leaf string
	changed    []byte
}

func linuxPanelChanges() []linuxPanelChange {
	app, _ := linuxPanelDocuments()
	return []linuxPanelChange{
		{"panel manifest", oasetup.PanelManifestBeside, []byte(`{"name":"` + linuxPanelApp + `","panel":{"sections":[{"id":"assistant","title":"Assistant changed","kind":"agent"}]},"wake":{"limits_host_tools":true}}`)},
		{"application manifest", oasetup.ApplicationManifestBeside, bytes.Replace(app, []byte("A helper that declares wake."), []byte("A helper that changed."), 1)},
	}
}

func linuxPanelEntry(run *selfRegisteredRun) applicationV3Registration {
	run.d.mu.Lock()
	defer run.d.mu.Unlock()
	return run.d.v3.entries[linuxPanelApp]
}

func registerLinuxPanelAgain(t *testing.T, run *selfRegisteredRun, subject rwire.Subject, program string) {
	t.Helper()
	if out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, ""); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("registration: %+v", out)
	}
}

func linuxPanelStarts(run *selfRegisteredRun, revision string) error {
	held, err := run.d.revalidateApplicationV3(run.ctx, fileid.Self, linuxPanelApp, revision)
	if err == nil {
		held.Close()
	}
	return err
}

// changeKeptUnsignedLinuxPanel registers the unsigned program, kept, then
// changes one document and registers it again. It returns the question that
// waits for the person.
func changeKeptUnsignedLinuxPanel(t *testing.T, run *selfRegisteredRun, subject rwire.Subject, program string, c linuxPanelChange, turnOff bool) asks.Record {
	t.Helper()
	run.d.connectRules = run.f.a.rights
	registerLinuxPanel(t, run, subject, program)
	revision := linuxPanelEntry(run).Revision
	if err := linuxPanelStarts(run, revision); err != nil {
		t.Fatalf("start check of the kept program: %v", err)
	}
	registerLinuxPanelAgain(t, run, subject, program)
	if again := linuxPanelEntry(run); again.Revision != revision || again.State != "enabled" {
		t.Fatalf("the same documents registered again: %+v, want revision %s enabled", again, revision)
	}
	if _, _, waiting := (&selfRegisteredQuestions{d: run.d}).selfEntry(linuxPanelApp); waiting {
		t.Fatal("the same documents registered again ask a question")
	}
	if turnOff {
		run.d.operator = func(p string) bool { return identity.SameSubjectProgram(p, run.f.panel.Program) }
		if out := run.d.changeApplicationV3(run.ctx, run.f.panel, linuxPanelApp, revision, "disabled"); out.Outcome != legacy.ApplicationOutcomeApplied {
			t.Fatalf("turning the app off: %+v", out)
		}
		revision = linuxPanelEntry(run).Revision
	}
	oasetup.WriteSignedBeside(t, program, c.leaf, c.changed, nil)
	if err := linuxPanelStarts(run, revision); !turnOff && !errors.Is(err, errApplicationV3ImageChanged) || err == nil {
		t.Fatalf("start check after the document changed: %v, want it refused", err)
	}
	registerLinuxPanelAgain(t, run, subject, program)
	entry := linuxPanelEntry(run)
	if entry.State != "pending" {
		t.Fatalf("entry after the document changed is %q, want pending", entry.State)
	}
	question := selfRegisteredQuestion(t, run.f, run.d, linuxPanelApp)
	registerLinuxPanelAgain(t, run, subject, program)
	if again := linuxPanelEntry(run); again.Revision != entry.Revision || again.State != "pending" {
		t.Fatalf("registering again while the question waits: %+v, want revision %s pending", again, entry.Revision)
	}
	if again := selfRegisteredQuestion(t, run.f, run.d, linuxPanelApp); again.ID != question.ID {
		t.Fatalf("registering again while the question waits asked %s besides %s", again.ID, question.ID)
	}
	if err := linuxPanelStarts(run, entry.Revision); err == nil {
		t.Fatal("the changed program starts before the person keeps it")
	}
	return question
}

// TestLinuxUnsignedProgramPanelChangeAsksAgain: the person's Keep of an
// unsigned program covers its image and both documents. A changed document
// refuses the program's starts; its next registration waits for the person
// with one question and its starts stay refused; the person's yes lets it
// start, and its recorded permission holds.
func TestLinuxUnsignedProgramPanelChangeAsksAgain(t *testing.T) {
	for _, c := range linuxPanelChanges() {
		t.Run(c.name, func(t *testing.T) {
			run, subject, program := linuxPanelRun(t, nil, true)
			if err := run.f.a.rights.policy.Set(subject, ActionApplicationManage, "account", true); err != nil {
				t.Fatal(err)
			}
			question := changeKeptUnsignedLinuxPanel(t, run, subject, program, c, false)
			answer(t, run.f, question.ID, "keep")
			waitDirectory(t, run.d, func() bool { return linuxPanelEntry(run).State == "enabled" })
			if err := linuxPanelStarts(run, linuxPanelEntry(run).Revision); err != nil {
				t.Fatalf("start after the person's yes: %v", err)
			}
			if outcome := run.f.a.rights.decide(run.ctx, subject, ActionApplicationManage, "account").Outcome; outcome != rwire.DecisionOutcomePermitted {
				t.Fatalf("the recorded permission after the person's yes: %v", outcome)
			}
		})
	}
}

// TestLinuxUnsignedProgramPanelChangeNotNow: the person's Not now leaves the
// changed program waiting and its starts refused, as at a first registration.
func TestLinuxUnsignedProgramPanelChangeNotNow(t *testing.T) {
	c := linuxPanelChanges()[0]
	run, subject, program := linuxPanelRun(t, nil, true)
	question := changeKeptUnsignedLinuxPanel(t, run, subject, program, c, false)
	answer(t, run.f, question.ID, "not_now")
	waitUnfollowed(t, run.k, question.ID)
	entry := linuxPanelEntry(run)
	if entry.State != "pending" {
		t.Fatalf("entry after Not now is %q, want pending", entry.State)
	}
	if err := linuxPanelStarts(run, entry.Revision); err == nil {
		t.Fatal("the changed program starts after Not now")
	}
}

// TestLinuxUnsignedProgramTurnedOffStaysOff: an app the person turned off
// whose documents changed waits for the person, and their yes keeps it off.
func TestLinuxUnsignedProgramTurnedOffStaysOff(t *testing.T) {
	c := linuxPanelChanges()[1]
	run, subject, program := linuxPanelRun(t, nil, true)
	question := changeKeptUnsignedLinuxPanel(t, run, subject, program, c, true)
	answer(t, run.f, question.ID, "keep")
	waitDirectory(t, run.d, func() bool { return linuxPanelEntry(run).State != "pending" })
	if entry := linuxPanelEntry(run); entry.State != "disabled" {
		t.Fatalf("the turned-off app after the person's yes is %q, want disabled", entry.State)
	}
}

// TestLinuxSignedProgramDocumentsChangeAsksNothing: a signed program whose
// Panel manifest changed under the same signer registers again without a
// question and stays on.
func TestLinuxSignedProgramDocumentsChangeAsksNothing(t *testing.T) {
	signer := oasetup.ListedLinuxSigner(t)
	run, subject, program := linuxPanelRun(t, &signer, true)
	registerLinuxPanel(t, run, subject, program)
	c := linuxPanelChanges()[0]
	oasetup.WriteSignedBeside(t, program, c.leaf, c.changed, &signer)
	registerLinuxPanelAgain(t, run, subject, program)
	if entry := linuxPanelEntry(run); entry.State != "enabled" || !bytes.Equal(keptLinuxPanel(run), c.changed) {
		t.Fatalf("signed program after its Panel manifest changed: state %q, Panel %q", entry.State, keptLinuxPanel(run))
	}
	if _, mark, waiting := (&selfRegisteredQuestions{d: run.d}).selfEntry(linuxPanelApp); waiting || mark.Question != "" {
		t.Fatalf("the signed change asked a question: waiting %v, mark %+v", waiting, mark)
	}
}

// restartLinuxPanel starts the runtime again from the same state folder, as
// the product's start loads it, with the Linux applications@3 decoder.
func restartLinuxPanel(t *testing.T, run *selfRegisteredRun, followed ...string) {
	t.Helper()
	run.native, run.decode = true, unsignedLinuxDecoder
	run.restart(t, followed...)
	run.d.connectRules = run.f.a.rights
}

// TestLinuxUnsignedProgramPanelChangeWaitsAcrossRestart: the question about
// changed documents waits once across a restart, and the person's yes turns
// the app on; an app the person turned off stays off.
func TestLinuxUnsignedProgramPanelChangeWaitsAcrossRestart(t *testing.T) {
	for _, c := range []struct {
		name    string
		turnOff bool
		want    string
	}{{"enabled", false, "enabled"}, {"turned off", true, "disabled"}} {
		t.Run(c.name, func(t *testing.T) {
			run, subject, program := linuxPanelRun(t, nil, true)
			question := changeKeptUnsignedLinuxPanel(t, run, subject, program, linuxPanelChanges()[0], c.turnOff)
			restartLinuxPanel(t, run, question.ID)
			if entry := linuxPanelEntry(run); entry.State != "pending" {
				t.Fatalf("entry after the restart is %q, want pending", entry.State)
			}
			if again := selfRegisteredQuestion(t, run.f, run.d, linuxPanelApp); again.ID != question.ID {
				t.Fatalf("the restart asked %s besides %s", again.ID, question.ID)
			}
			answer(t, run.f, question.ID, "keep")
			waitDirectory(t, run.d, func() bool { return linuxPanelEntry(run).State != "pending" })
			if entry := linuxPanelEntry(run); entry.State != c.want {
				t.Fatalf("entry after the person's yes is %q, want %s", entry.State, c.want)
			}
		})
	}
}

// TestLinuxOwnRegistrationNamingItsRevisionKeepsTheChosenState: a program's
// own registration keeps the state the person chose, also when it names the
// entry's revision.
func TestLinuxOwnRegistrationNamingItsRevisionKeepsTheChosenState(t *testing.T) {
	c := linuxPanelChanges()[0]
	t.Run("changed documents", func(t *testing.T) {
		run, subject, program := linuxPanelRun(t, nil, true)
		run.d.connectRules = run.f.a.rights
		registerLinuxPanel(t, run, subject, program)
		revision := linuxPanelEntry(run).Revision
		oasetup.WriteSignedBeside(t, program, c.leaf, c.changed, nil)
		if out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, revision); out.Outcome != legacy.ApplicationOutcomeApplied {
			t.Fatalf("registration naming its revision: %+v", out)
		}
		if e := linuxPanelEntry(run); e.State != "pending" || linuxPanelStarts(run, e.Revision) == nil {
			t.Fatalf("entry after changed documents is %q, want pending and refused", e.State)
		}
	})
	t.Run("waiting entry", func(t *testing.T) {
		run, subject, program := linuxPanelRun(t, nil, true)
		run.d.connectRules = run.f.a.rights
		registerLinuxPanel(t, run, subject, program)
		oasetup.WriteSignedBeside(t, program, c.leaf, c.changed, nil)
		registerLinuxPanelAgain(t, run, subject, program)
		pending := linuxPanelEntry(run).Revision
		if out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, pending); out.Outcome != legacy.ApplicationOutcomeApplied {
			t.Fatalf("registration naming the waiting revision: %+v", out)
		}
		if e := linuxPanelEntry(run); e.State != "pending" || e.Revision != pending || linuxPanelStarts(run, e.Revision) == nil {
			t.Fatalf("waiting entry after its own registration: %+v, want pending at %s and refused", e, pending)
		}
		if out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, "0123456789abcdef0123456789abcdef0123456789abcdef"); out.Outcome != legacy.ApplicationOutcomeConflict {
			t.Fatalf("registration naming another revision: %+v, want conflict", out)
		}
	})
	t.Run("turned off", func(t *testing.T) {
		run, subject, program := linuxPanelRun(t, nil, true)
		run.d.connectRules = run.f.a.rights
		registerLinuxPanel(t, run, subject, program)
		run.d.operator = func(p string) bool { return identity.SameSubjectProgram(p, run.f.panel.Program) }
		if out := run.d.changeApplicationV3(run.ctx, run.f.panel, linuxPanelApp, linuxPanelEntry(run).Revision, "disabled"); out.Outcome != legacy.ApplicationOutcomeApplied {
			t.Fatalf("turning the app off: %+v", out)
		}
		revision := linuxPanelEntry(run).Revision
		if out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, revision); out.Outcome != legacy.ApplicationOutcomeApplied {
			t.Fatalf("registration naming its revision: %+v", out)
		}
		if e := linuxPanelEntry(run); e.State != "disabled" {
			t.Fatalf("turned-off app after its own registration is %q, want disabled", e.State)
		}
	})
}

// TestLinuxWaitingEntryTurnedOffStaysOffAcrossRestart: an entry an earlier
// version left waiting, whose app the person turned off, stays off when a
// start registers it.
func TestLinuxWaitingEntryTurnedOffStaysOffAcrossRestart(t *testing.T) {
	run, subject, program := linuxPanelRun(t, nil, true)
	question := changeKeptUnsignedLinuxPanel(t, run, subject, program, linuxPanelChanges()[0], true)
	if !run.d.lock(run.ctx) {
		t.Fatal("directory lock")
	}
	err := run.d.withRegistrationStorageLocked(run.ctx, func(map[string]legacy.ApplicationDescriptor) error {
		next := maps.Clone(run.d.v3.entries)
		e := next[linuxPanelApp]
		e.Question = ""
		next[linuxPanelApp] = e
		return run.d.v3.persistLocked(run.ctx, next)
	})
	run.d.unlock()
	if err != nil {
		t.Fatal(err)
	}
	restartLinuxPanel(t, run, question.ID)
	if e := linuxPanelEntry(run); e.State != "disabled" {
		t.Fatalf("turned-off app after the start is %q, want disabled", e.State)
	}
}

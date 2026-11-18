//go:build windows

package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"slices"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// turnOffSelfRegistered registers the unsigned app on its own and turns it
// off as the person does on its page.
func turnOffSelfRegistered(t *testing.T) *unsignedRun {
	t.Helper()
	run := newUnsignedRun(t, "ComfyUI")
	// The app has no OpenAbstractions installer: both roots are empty.
	machine, account := oasetup.IntegrationMachineRoot, oasetup.IntegrationAccountRoot
	oasetup.IntegrationMachineRoot, oasetup.IntegrationAccountRoot = func() string { return "" }, func() string { return "" }
	t.Cleanup(func() { oasetup.IntegrationMachineRoot, oasetup.IntegrationAccountRoot = machine, account })
	e := run.register(t)
	run.d.operator = func(program string) bool { return oasetup.SamePrograms(program, run.f.panel.Program) }
	off := run.d.removeForPerson(run.ctx, run.f.panel, applications.ChangeRequest{Application: run.application(), ExpectedRevision: e.Revision}, func() error { return nil })
	if off.Outcome != applications.OutcomeApplied {
		t.Fatalf("Turn off: %+v", off)
	}
	return run
}

// typedCallAs runs one typed feature call of program against a fresh typed
// runtime that reads run's Turn off records, and reports the refusal's
// words and how many questions the book holds.
func typedCallAs(t *testing.T, run *unsignedRun, program string) (causes []string, questions int) {
	t.Helper()
	a, subject := typedRuntime(t)
	if program != "" {
		subject.Program = program
	}
	a.rights.turnedOff = run.d.turnedOffProgram
	selection := typedTestSelection(false)
	operation := rwire.ConcreteResource{Permission: selection.Permission, Target: selection.Selector.Target}
	asked := &inference.Asked{}
	decision := a.rights.decideTypedAsking(inference.WithAsked(context.Background(), asked), subject, operation)
	if decision.Outcome != rwire.BatchCheckOutcomeChecked || decision.Outcomes[0] != rwire.DecisionOutcomeNotGranted {
		t.Fatalf("decision %+v", decision)
	}
	records, _, err := a.book.ApplicationHistory()
	if err != nil {
		t.Fatal(err)
	}
	// One question is one id, whether the Book holds it or the call names it.
	ids := map[string]bool{}
	for _, r := range records {
		ids[r.ID] = true
	}
	for _, id := range asked.IDs() {
		ids[id] = true
	}
	return asked.Causes(), len(ids)
}

// A turned-off app's feature call asks nothing and names the cause, with the
// registration gone and only the Turn off record left.
func TestFeatureCallAfterTurnOffAsksNothingAndNamesTheCause(t *testing.T) {
	cases := map[string]func(*testing.T) *unsignedRun{
		"installed app":       func(t *testing.T) *unsignedRun { run, _ := turnedOffInstall(t, owner); return run },
		"self-registered app": turnOffSelfRegistered,
	}
	for name, turnOff := range cases {
		t.Run(name, func(t *testing.T) {
			run := turnOff(t)
			if _, _, ok := run.entry(); ok {
				t.Fatal("Turn off left the registration")
			}
			causes, questions := typedCallAs(t, run, identity.NormalizeSubjectProgram(run.program))
			if questions != 0 {
				t.Fatalf("a turned-off app's call raised %d questions", questions)
			}
			if !slices.Contains(causes, applicationTurnedOffReason) {
				t.Fatalf("the refusal does not name Turn off: %v", causes)
			}
		})
	}
}

// A program that no app holds keeps its per-use questions.
func TestTurnOffLeavesAProgramOfNoAppAsking(t *testing.T) {
	run := turnOffSelfRegistered(t)
	causes, questions := typedCallAs(t, run, "")
	if questions != 1 || len(causes) != 0 {
		t.Fatalf("a program of no app: %d questions, causes %v", questions, causes)
	}
}

// A program file two apps hold, live or turned off, keeps asking.
func TestTurnOffLeavesAFileTwoAppsShareAsking(t *testing.T) {
	run := turnOffSelfRegistered(t)
	all, err := run.d.v3.readRemovals(run.ctx)
	if err != nil || len(all.Removals) != 1 {
		t.Fatalf("removals %+v %v", all, err)
	}
	other := all.Removals[0]
	other.Application, other.Title = "other-app", "Other app"
	if err := run.d.v3.recordRemoval(run.ctx, other); err != nil {
		t.Fatal(err)
	}
	if title, off := run.d.turnedOffProgram(run.ctx, run.subject.Program); off {
		t.Fatalf("a file two apps share was silenced as %q", title)
	}
}

// Activity writes one line per turned-off app and pace interval.
func TestTurnedOffActivityOncePerInterval(t *testing.T) {
	run := turnOffSelfRegistered(t)
	var lines []string
	run.d.activity = func(event, msg string, _ map[string]string) {
		lines = append(lines, event+": "+msg)
	}
	for range 3 {
		if _, off := run.d.turnedOffProgram(run.ctx, run.subject.Program); !off {
			t.Fatal("the turned-off app is not found through its Turn off record")
		}
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "is turned off in OpenAbstractions. Turn it on under Apps.") {
		t.Fatalf("activity lines: %q", lines)
	}
}

// A Turn off recorded before the app had an install id leaves the app
// asking once it is installed: the record names no current install.
func TestTurnOffBeforeAnInstallLeavesTheInstalledAppAsking(t *testing.T) {
	run, folder := turnedOffInstall(t, owner)
	if err := run.d.v3.editRemovals(run.ctx, func(all *applicationRemovals) error {
		all.Removals[0].Install = ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	writeInstallRecord(t, folder, oasetup.IntegrationInstall{Format: 3, Program: run.program, Install: "B", InstalledBy: run.d.owner})
	if title, off := run.d.turnedOffProgram(run.ctx, identity.NormalizeSubjectProgram(run.program)); off {
		t.Fatalf("an installed app was silenced by a Turn off of no install as %q", title)
	}
}

// Turn off, then a new install in this account, then the app's feature
// call: the call is not silenced, raises its one first-use question, and
// after the person's Allow the same call is permitted.
func TestTurnedOffThenInstalledFeatureCallWorks(t *testing.T) {
	run, folder := turnedOffInstall(t, owner)
	writeInstallRecord(t, folder, oasetup.IntegrationInstall{Format: 3, Program: run.program, Install: "B", InstalledBy: run.d.owner})
	run.discover(t)
	if _, _, ok := run.entry(); !ok {
		t.Fatal("the new install left the app off")
	}
	a, subject := typedRuntime(t)
	by := subject
	subject.Program = identity.NormalizeSubjectProgram(run.program)
	a.rights.turnedOff = run.d.turnedOffProgram
	selection := typedTestSelection(false)
	operation := rwire.ConcreteResource{Permission: selection.Permission, Target: selection.Selector.Target}
	asked := &inference.Asked{}
	decision := a.rights.decideTypedAsking(inference.WithAsked(context.Background(), asked), subject, operation)
	if decision.Outcome != rwire.BatchCheckOutcomeChecked || decision.Outcomes[0] != rwire.DecisionOutcomeNotGranted {
		t.Fatalf("first call %+v", decision)
	}
	if causes := asked.Causes(); slices.Contains(causes, applicationTurnedOffReason) {
		t.Fatalf("the installed app is still silenced: %v", causes)
	}
	ids := asked.IDs()
	if len(ids) != 1 {
		t.Fatalf("the first call raised %d questions", len(ids))
	}
	if _, outcome, err := a.book.AnswerTypedPermissionIfPendingAuthorized(ids[0], "allow", func(asks.Record, string) error { return nil }); err != nil || outcome != "answered" {
		t.Fatalf("Allow: %s %v", outcome, err)
	}
	snap, err := a.rights.policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if edit, err := a.applyPermissionAllow(t.Context(), by, snap.Revision, ids[0], func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("saving the Allow: %+v %v", edit, err)
	}
	again := a.rights.decideTypedAsking(inference.WithAsked(context.Background(), &inference.Asked{}), subject, operation)
	if again.Outcome != rwire.BatchCheckOutcomeChecked || again.Outcomes[0] != rwire.DecisionOutcomePermitted {
		t.Fatalf("the call after Allow: %+v", again)
	}
}

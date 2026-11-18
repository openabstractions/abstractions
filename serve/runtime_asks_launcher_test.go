package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// programFileName spells a Windows program file name as this platform's:
// the ".exe" suffix names a program on Windows only.
func programFileName(name string) string {
	if runtime.GOOS == "windows" {
		return name
	}
	return strings.TrimSuffix(name, ".exe")
}

// connectorFixture is the answerer fixture with Claude's helper, the
// connector, and Claude, the app that starts it, as program files.
func connectorFixture(t *testing.T) (*answererFixture, answerer, launcher) {
	t.Helper()
	f := newAnswererFixture(t)
	dir := filepath.Dir(f.panel.Program)
	file := func(name string) string {
		path := filepath.Join(dir, programFileName(name))
		if err := os.WriteFile(path, []byte(name), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	connector := answerer{subject: rwire.Subject{Account: f.answerer.Account, Program: file("oa-claude-integration.exe")}}
	claude := launcher{subject: rwire.Subject{Account: f.answerer.Account, Program: file("claude.exe")},
		publisher: asks.Publisher{Subject: "CN=Example Agent Vendor", Trusted: true}, pinned: true}
	return f, connector, claude
}

func bound(t *testing.T, f *answererFixture, connector answerer, l launcher) answerer {
	t.Helper()
	who, refusal := f.a.bindLauncher(connector, l, nil)
	if refusal != "" {
		t.Fatal(refusal)
	}
	return who
}

// Binding still identifies the launcher for a diagnostic. Its enrollment
// gives no answering authority to the connector.
func TestConnectorWithAnEnrolledLauncherKeepsQuestionsWithThePerson(t *testing.T) {
	f, connector, claude := connectorFixture(t)
	if !f.a.connector(connector.subject.Program, asks.Publisher{}) || f.a.connector(claude.subject.Program, claude.publisher) {
		t.Fatal("connector classification")
	}
	who := bound(t, f, connector, claude)
	if who.subject != claude.subject || who.connector != connector.subject.Program {
		t.Fatalf("the answerer is not the launcher: %+v", who)
	}
	if edit := f.enroll(t, claude.subject); edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("enroll %v", edit.Outcome)
	}
	lookup := f.ask(t, f.comfy, host.ModelLookupAction, "hf")
	if f.answerable(who, lookup, "allow") {
		t.Fatal("routine question listed to the connector")
	}
	before := f.revision(t)
	if outcome, effect := f.answer(who, lookup.ID, "allow"); outcome != "forbidden" || effect != askswire.ResponderEffectOutcomeNone {
		t.Fatalf("%s %s", outcome, effect)
	}
	record, found, err := f.a.book.ApplicationRecord(lookup.ID)
	if err != nil || !found || !record.Pending() || f.revision(t) != before {
		t.Fatal("connector changed the question or policy", record, err)
	}
	if got := f.a.askForAnswering(t.Context(), who); got.Outcome != rwire.DecisionOutcomeForbidden {
		t.Fatal(got)
	}
}

// Ruling test 2: a connector started by powershell.exe answers nothing. An
// operating-system program names no publisher, and a script host that did
// is still no answerer (ASK-R7).
func TestAConnectorStartedByPowerShellAnswersNothing(t *testing.T) {
	f, connector, _ := connectorFixture(t)
	// A launcher is named by this platform's absolute path.
	program := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	if runtime.GOOS != "windows" {
		program = "/usr/bin/pwsh"
	}
	powershell := launcher{subject: rwire.Subject{Account: f.answerer.Account, Program: program}}
	if _, refusal := f.a.bindLauncher(connector, powershell, nil); refusal != launcherUnidentified {
		t.Fatalf("unpinned launcher: %q", refusal)
	}
	powershell.pinned = true
	who := bound(t, f, connector, powershell)
	if edit := f.enroll(t, powershell.subject); edit.Outcome == rwire.PolicyEditOutcomeApplied {
		t.Fatal("a script host was enrolled")
	}
	lookup := f.ask(t, f.comfy, host.ModelLookupAction, "hf")
	if f.answerable(who, lookup, "allow") {
		t.Fatal("a script host's connector is offered a question")
	}
	if outcome, _ := f.answer(who, lookup.ID, "allow"); outcome != "forbidden" {
		t.Fatalf("a script host's connector answered: %s", outcome)
	}
	if got := f.a.askForAnswering(context.Background(), who); got.Outcome != rwire.DecisionOutcomeForbidden {
		t.Fatalf("a script host's connector asked to answer: %s", got.Outcome)
	}
}

// Ruling test 3: a connector whose launcher exited before it could be read
// is refused, and so is one started by another connector or another account.
func TestAConnectorWithoutAProvenLauncherIsRefused(t *testing.T) {
	f, connector, claude := connectorFixture(t)
	if _, refusal := f.a.bindLauncher(connector, launcher{}, identity.ErrNoLauncher); refusal != launcherUnread {
		t.Fatalf("exited launcher: %q", refusal)
	}
	other := claude
	other.subject.Account = "S-1-5-21-0-0-0-1001"
	gateway := launcher{subject: rwire.Subject{Account: f.answerer.Account, Program: filepath.Join(filepath.Dir(claude.subject.Program), "openabstractions-mcp.exe")}, pinned: true}
	for _, test := range []struct {
		launcher launcher
		refusal  string
	}{{other, launcherAccount}, {gateway, launcherConnector}} {
		if _, refusal := f.a.bindLauncher(connector, test.launcher, nil); refusal != test.refusal {
			t.Fatalf("refusal %q, want %q", refusal, test.refusal)
		}
	}
}

func TestLauncherRefusalDiagnosticOmitsOtherAndUnknownAccounts(t *testing.T) {
	for _, test := range []struct {
		connectorAccount string
		parentAccount    string
		refusal          string
	}{
		{"owner", "other", launcherAccount},
		{"owner", "other", launcherUnidentified},
		{"owner", "", launcherUnread},
		{"", "", launcherUnread},
	} {
		// This sentinel carries no native attributes or proof. The account
		// comparison must withhold it before inspecting any launcher facts.
		l := launcher{subject: rwire.Subject{Account: test.parentAccount}, peer: &identity.Peer{}}
		if parent, reason := l.refusalDiagnostic(test.connectorAccount, test.refusal); parent != nil || reason != test.refusal {
			t.Errorf("refusal %q recorded launcher facts or changed reason", test.refusal)
		}
	}
}

// A connector's own enrollment does not grant use or raise an enrollment question.
func TestAConnectorOnlyEnrollmentIsVoid(t *testing.T) {
	f, connector, claude := connectorFixture(t)
	if edit := f.enroll(t, connector.subject); edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("enroll %v", edit.Outcome)
	}
	who := bound(t, f, connector, claude)
	lookup := f.ask(t, f.comfy, host.ModelLookupAction, "hf")
	if outcome, _ := f.answer(who, lookup.ID, "allow"); outcome != "forbidden" {
		t.Fatalf("a connector-only enrollment answered: %s", outcome)
	}
	if got := f.a.askForAnswering(context.Background(), who); got.Outcome != rwire.DecisionOutcomeForbidden {
		t.Fatalf("requesting enrollment: %s", got.Outcome)
	}
	entries, _, err := f.a.book.ApplicationHistoryScoped()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if _, action, _, ok := asks.FirstUse(e.Record.Key, e.Record.About, e.Record.Text); ok && action == asks.AnswerAction {
			t.Fatal("connector raised an enrollment question")
		}
	}
}

// An enrolled launcher cannot answer its helper's question through a connector.
func TestAConnectorStaysAPartyToItsLaunchersAnswers(t *testing.T) {
	f, connector, claude := connectorFixture(t)
	f.enroll(t, claude.subject)
	who := bound(t, f, connector, claude)
	own := f.ask(t, connector.subject, host.ModelLookupAction, "hf")
	if outcome, _ := f.answer(who, own.ID, "allow"); outcome != "forbidden" {
		t.Fatalf("Claude answered its own helper's question: %s", outcome)
	}
	if f.decide(connector.subject, host.ModelLookupAction, "hf") != rwire.DecisionOutcomeNotGranted {
		t.Fatal("self-approval landed")
	}
}

// First-use questions stay with the person even when the direct assistant is enrolled.
func TestDirectAnswererCannotAnswerQuestionsAboutConnectors(t *testing.T) {
	f, connector, claude := connectorFixture(t)
	if edit := f.enroll(t, claude.subject); edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatal("enroll direct answerer", edit.Outcome)
	}
	dir := filepath.Dir(connector.subject.Program)
	other := rwire.Subject{Account: claude.subject.Account, Program: filepath.Join(dir, "oa-codex-integration.exe")}
	if err := os.WriteFile(other.Program, []byte("codex helper"), 0o755); err != nil {
		t.Fatal(err)
	}
	who := answerer{subject: claude.subject, publisher: claude.publisher}
	if enrolled, _, err := f.a.answererGate(t.Context(), who); err != nil || !enrolled {
		t.Fatal("direct answerer did not pass enrollment", enrolled, err)
	}
	before := f.revision(t)
	targets := []rwire.Subject{connector.subject, other, f.comfy}
	ids := make([]string, len(targets))
	for i, target := range targets {
		q := f.ask(t, target, host.ModelLookupAction, "hf")
		ids[i] = q.ID
		if outcome, effect := f.answer(who, q.ID, "allow"); outcome != "forbidden" || effect != askswire.ResponderEffectOutcomeNone {
			t.Fatalf("Claude answered for %s: %s %s", target.Program, outcome, effect)
		}
	}
	for _, id := range ids {
		if record, found, err := f.a.book.ApplicationRecord(id); err != nil || !found || !record.Pending() {
			t.Fatal("the first-use question did not stay pending", id, record, err)
		}
	}
	if after := f.revision(t); after != before {
		t.Fatal("a refused answer changed Rights", before, after)
	}
}

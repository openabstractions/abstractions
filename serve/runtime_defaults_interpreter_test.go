package main

import (
	"path/filepath"
	"runtime"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/privatedir/privatetest"
	"github.com/openabstractions/abstraction-identity/hostfixture"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// channelDefaults are the four always-on account defaults a fresh program
// receives.
var channelDefaults = []struct{ action, resource string }{
	{rights.ActionApplicationRegisterSelf, "account"},
	{rights.ActionQuestionAsk, "account"},
	{rights.ActionApplicationAnnounce, "app:editor"},
	{grants.NotificationPostAction, "account"},
}

// An image carrying an interpreter's command-line entry point receives no
// account-wide default, decided from its file alone. On Linux and macOS
// python3 copied to tool, on Windows python.exe stripped of its signature and
// version resource and renamed, reads interpreter-image and gets not_granted
// on each default.
func TestAnInterpreterImageReceivesNoAccountDefault(t *testing.T) {
	python, ok := hostfixture.InstalledPython()
	if !ok {
		t.Skip("no Python interpreter runs here")
	}
	name := "tool"
	if runtime.GOOS == "windows" {
		name = "tool.exe"
	}
	program := hostfixture.UnsignedCopy(t, python, t.TempDir(), name, true)
	if got := identity.ClassifyProgram(program, identity.Code{}).ForeignCode; got != identity.ForeignCodeInterpreterImage {
		t.Fatalf("the copy reads evidence %q, want %q", got, identity.ForeignCodeInterpreterImage)
	}
	r := testRights(t, privatetest.Dir(t))
	if err := r.install(defaultActions, nil); err != nil {
		t.Fatal(err)
	}
	subject := rwire.Subject{Account: r.owner, Program: program}
	if !defaultExcluded(subject) {
		t.Fatal("the default exclusion misses the interpreter image")
	}
	app := rwire.Subject{Account: r.owner, Program: filepath.Join(privatetest.Dir(t), "app.exe")}
	for _, d := range channelDefaults {
		if got := r.decide(t.Context(), subject, d.action, d.resource).Outcome; got != rwire.DecisionOutcomeNotGranted {
			t.Errorf("python3 copied to %s: %s on %s = %s, want not_granted", name, d.action, d.resource, got)
		}
		if got := r.decide(t.Context(), app, d.action, d.resource).Outcome; got != rwire.DecisionOutcomePermitted {
			t.Errorf("an ordinary program: %s on %s = %s, want permitted", d.action, d.resource, got)
		}
	}
}

// A shared command-line client on identity's reviewed list acts for whoever
// runs it and receives no account-wide default, by its file name.
func TestASharedClientReceivesNoAccountDefault(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"curl", "curl.exe", "wget", "wget.exe"} {
		if !defaultExcluded(rwire.Subject{Account: "person", Program: filepath.Join(dir, name)}) {
			t.Errorf("%s receives the account defaults", name)
		}
	}
}

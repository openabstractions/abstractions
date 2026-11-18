package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The command line's question names the program that started it, past
// every script host; at the desktop shell, the script host the person typed
// in; and an unknown program when no launcher binds.
func TestCommandLineRequesterIsItsLauncherPastScriptHosts(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the chains below are Windows paths")
	}
	c, r := changeGateUnit(t, true)
	c.title = func(_ context.Context, program string) (string, error) {
		if filepath.Base(program) == "claude.exe" {
			return "Claude", nil
		}
		return "", nil
	}
	shell := filepath.Join(os.Getenv("SystemRoot"), "explorer.exe")
	by := rwire.Subject{Account: r.owner, Program: r.operators[0]}
	for name, tc := range map[string]struct {
		chain   []string
		words   string
		through string
	}{
		"an app":        {[]string{`C:\tools\bash.exe`, `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`, `C:\apps\claude.exe`}, "Claude", "Through: PowerShell, then Bash, then the OpenAbstractions command line"},
		"a typed shell": {[]string{`C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`, shell}, "PowerShell", "Through: the OpenAbstractions command line"},
		"unknown":       {[]string{`C:\tools\bash.exe`}, unknownRequester, "Through: Bash, then the OpenAbstractions command line"},
		// A launcher of another account reads as unknown.
		"another user": {[]string{`C:\tools\bash.exe`, "other:" + `C:\apps\claude.exe`}, unknownRequester, "Through: Bash, then the OpenAbstractions command line"},
	} {
		chain := tc.chain
		c.launcherOf = func(p *identity.Peer) (*identity.Peer, string, string, identity.Code, bool) {
			if len(chain) == 0 {
				return nil, "", "", identity.Code{}, false
			}
			path, account := chain[0], r.owner
			chain = chain[1:]
			if other, ok := strings.CutPrefix(path, "other:"); ok {
				path, account = other, "S-1-5-21-other"
			}
			return &identity.Peer{}, path, account, identity.Code{}, true
		}
		got := c.requesterOf(&identity.Peer{}, by)
		if got.words != tc.words || got.through() != tc.through {
			t.Errorf("%s: %q, %q; want %q, %q", name, got.words, got.through(), tc.words, tc.through)
		}
	}
	// The question records the launcher as its asker and what the call
	// passed through; with no launcher bound it stays the runtime's.
	if err := r.policy.RegisterAction("example.app/use"); err != nil {
		t.Fatal(err)
	}
	ask := func(chain []string, resource string) asks.Record {
		t.Helper()
		c.launcherOf = func(p *identity.Peer) (*identity.Peer, string, string, identity.Code, bool) {
			if len(chain) == 0 {
				return nil, "", "", identity.Code{}, false
			}
			path, account := chain[0], r.owner
			chain = chain[1:]
			if other, ok := strings.CutPrefix(path, "other:"); ok {
				path, account = other, "S-1-5-21-other"
			}
			return &identity.Peer{}, path, account, identity.Code{}, true
		}
		rule := rwire.PolicyRule{Subject: rwire.Subject{Account: r.owner, Program: filepath.Join(t.TempDir(), "app.exe")}, Action: "example.app/use", Resource: resource, Permit: true}
		req, outcome := c.admitWith(by, c.requesterOf(&identity.Peer{}, by), rwire.PolicyChange{Kind: rwire.ChangeKindSetRule, Rule: &rule}, nil)
		if req == nil || outcome != rwire.ChangeRequestOutcomePending {
			t.Fatalf("the request was not admitted: %v", outcome)
		}
		record, found, err := c.asks.book.ApplicationRecord(req.question)
		if err != nil || !found {
			t.Fatalf("the question: %v %v", found, err)
		}
		return record
	}
	if record := ask([]string{`C:\tools\bash.exe`, `C:\apps\claude.exe`}, "1"); !identity.SameSubjectProgram(record.AskerProgram, `C:\apps\claude.exe`) ||
		record.Via.Notes != "via "+r.operators[0]+`, C:\tools\bash.exe` || !strings.HasPrefix(record.Text, "Let Claude ") {
		t.Errorf("a launcher's question records %q via %q: %q", record.AskerProgram, record.Via.Notes, record.Text)
	}
	if record := ask(nil, "2"); !identity.SameSubjectProgram(record.AskerProgram, r.self().Program) || !strings.HasPrefix(record.Text, "Let an unknown program ") {
		t.Errorf("an unbound launcher's question records %q: %q", record.AskerProgram, record.Text)
	}

	// An app's own call names the app; the walk is the command line's.
	if got := c.requesterOf(&identity.Peer{}, rwire.Subject{Account: r.owner, Program: `C:\apps\claude.exe`}); got.words != "Claude" || got.through() != "" {
		t.Errorf("an app's own call reads %+v", got)
	}
}

// testLauncherWords names testLauncherChain's launcher by its file title.
var testLauncherWords = "terminal-app" + testExe

// testExe is the platform's program file extension.
var testExe = map[bool]string{true: ".exe"}[runtime.GOOS == "windows"]

// testLauncherChain is a command line started from Bash in an app named
// terminal-app, for tests that run the command line in their own process.
func testLauncherChain(t *testing.T, account string) func(*identity.Peer) (*identity.Peer, string, string, identity.Code, bool) {
	dir := t.TempDir()
	return func(p *identity.Peer) (*identity.Peer, string, string, identity.Code, bool) {
		if p == nil || p.Platform != "test-bash" {
			return &identity.Peer{Platform: "test-bash"}, filepath.Join(dir, "bash"+testExe), account, identity.Code{}, true
		}
		return &identity.Peer{Platform: "test-app"}, filepath.Join(dir, testLauncherWords), account, identity.Code{}, true
	}
}

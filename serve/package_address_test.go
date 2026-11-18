//go:build oa_identitytest

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/identitytest"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

const (
	codexFamily    = "OpenAI.Codex_2p2nqsd0c76g0"
	codexInstalled = "OpenAI.Codex_26.1218.14179.0_x64__2p2nqsd0c76g0"
	holdAction     = "abstraction.resource/hold"
)

// packageAddressFixture is an OS package root holding the installed Codex
// package with the files at relatives, and the runtime's rights on a fresh
// state.
type packageAddressFixture struct {
	packages string
	folder   string
	options  runtimeFlags
	rights   *runtimeRights
	owner    string
}

func newPackageAddressFixture(t *testing.T, relatives ...string) *packageAddressFixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &packageAddressFixture{packages: filepath.Join(base, "WindowsApps")}
	f.folder = filepath.Join(f.packages, codexInstalled)
	for _, rel := range relatives {
		writeFixtureProgram(t, filepath.Join(f.folder, rel))
	}
	identitytest.New(t, identitytest.Facts{Path: filepath.Join(f.folder, relatives[0]), Package: codexInstalled, PackageRoot: f.folder})
	saved := openPackageProgram
	t.Cleanup(func() { openPackageProgram = saved })
	openPackageProgram = func(_ context.Context, family, rel string) (heldPackageProgram, error) {
		if family != codexFamily {
			return nil, os.ErrNotExist
		}
		file, err := os.Open(filepath.Join(f.folder, rel))
		if err != nil {
			return nil, err
		}
		return heldFixtureProgram{file}, nil
	}
	f.options, _ = isolatedRuntime(t)
	f.rights = configuredRights(t, f.options.stateDir)
	f.owner = f.rights.self().Account
	if err := f.rights.policy.RegisterActions([]string{holdAction}); err != nil {
		t.Fatal(err)
	}
	return f
}

func writeFixtureProgram(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("MZ fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// answer saves the person's answer for program at the instant at.
func (f *packageAddressFixture) answer(t *testing.T, program, resource string, permit bool, at time.Time) {
	t.Helper()
	f.rights.policy.Clock = func() time.Time { return at }
	defer func() { f.rights.policy.Clock = nil }()
	if err := f.rights.policy.Set(rwire.Subject{Account: f.owner, Program: program}, holdAction, resource, permit); err != nil {
		t.Fatal(err)
	}
}

// restart starts the rights again on the same state and returns the saved
// rules.
func (f *packageAddressFixture) restart(t *testing.T) []storedRule {
	t.Helper()
	f.rights.close()
	r, err := composeRightsBeforeLoad(t.Context(), f.options)
	closeRightsAtCleanup(t, r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.close)
	f.rights = r
	return storedRulesOf(t, r.path)
}

func heldFacts(t *testing.T, program string, code identity.Code, proof identity.Proof) identity.ProgramFacts {
	t.Helper()
	file, err := os.Open(program)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	return identity.FactsOfHeldFile(file, program, code, proof)
}

// Claude's publisher rules stay as they are, and a Connect of a packaged
// program that states its product saves its publisher.
func TestClaudePermitsStayUnderPublisher(t *testing.T) {
	rel := filepath.Join("app", "claude.exe")
	f := newPackageAddressFixture(t, rel)
	program := filepath.Join(f.folder, rel)
	code := identity.Code{Trusted: true, Organization: "Anthropic, PBC", CommonName: "Anthropic, PBC", Country: "US", Product: "Claude", OriginalName: "claude.exe"}
	publisher, ok := identity.PublisherSubject(program, code, identity.ProofBound)
	if !ok {
		t.Fatal("the fixture states no publisher")
	}
	if got, _ := f.rights.policy.ConnectSubject(f.owner, heldFacts(t, program, code, identity.ProofBound)); got.Program != publisher {
		t.Fatalf("Connect saves claude.exe under %q, want %q", got.Program, publisher)
	}
	f.answer(t, publisher, "card:0", true, time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC))
	found := false
	for _, rule := range f.restart(t) {
		found = found || rule.Subject.Program == publisher && rule.Resource == "card:0" && rule.Permit
	}
	if !found {
		t.Fatal("Claude's publisher rule did not stay")
	}
}

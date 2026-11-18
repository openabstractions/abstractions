//go:build oa_identitytest

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	credentials "github.com/openabstractions/abstraction-credentials/go"
	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	credservice "github.com/openabstractions/abstraction-credentials/go/service"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/identitytest"
	gateway "github.com/openabstractions/abstraction-inference/adapters/go/gateway"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
)

// Ruling 40's second addendum: a key minted for a packaged program names its
// package family, the subject the window binds for that package's processes,
// and the window compares the family. A Store-Python-shaped caller, a
// python3.12.exe inside an installed PythonSoftwareFoundation.Python.3.12
// package with that package's identity, is bound as msix:<family>; the key
// minted for its image path names the family, repeats the
// script-host warning in its reason, and verifies for that caller. The same
// key presented by a program bound by its image path is the wrong program.
func TestIssueKeyForAPackagedProgramNamesItsFamily(t *testing.T) {
	const full = "PythonSoftwareFoundation.Python.3.12_3.12.1008.0_x64__qbz5n2kfra8p0"
	const family = identity.PackagedProgramPrefix + "PythonSoftwareFoundation.Python.3.12_qbz5n2kfra8p0"
	root := filepath.Join(t.TempDir(), full)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	python := filepath.Join(root, "python3.12.exe")
	panel := filepath.Join(t.TempDir(), "panel.exe")
	for _, f := range []string{python, panel} {
		if err := os.WriteFile(f, []byte("fixture"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	state := t.TempDir()
	r := testRights(t, state)
	holder, err := credentials.Open(credentials.Config{Backend: &privateReleaseMemory{values: map[string][]byte{}}, Namespace: "packaged-keys"})
	if err != nil {
		t.Fatal(err)
	}
	c := &runtimeCredentials{runtimeRights: r, holder: holder, host: &credservice.Host{}}
	c.host.Authorization = credservice.AuthorizationConfig{Admit: c.admitScoped, Quiet: c.checkScoped, Legacy: c.checkLegacy}
	r.configure(&host.Options{Credentials: c.host, OnError: func(err error) { t.Error(err) }}, nil)
	if err := r.install(append(append([]string{inference.ActionKeyIssue}, firstUseActions...), cwire.ResourceActions...), nil); err != nil {
		t.Fatal(err)
	}
	peers := identitytest.New(t,
		identitytest.Facts{User: identity.User{Kind: "windows", SID: r.owner}, Path: python, Package: full, PackageRoot: root},
		identitytest.Facts{User: identity.User{Kind: "windows", SID: r.owner}, Path: panel})
	// The window binds a caller's program as identity.SubjectProgram names it.
	program, err := identity.SubjectProgram(peers[0], identity.ProofBound)
	if err != nil || program != family {
		t.Fatalf("the packaged caller is bound as %q (%v), want %s", program, err, family)
	}
	bound := inference.Subject{Account: r.owner, Program: program}
	issuer, err := identity.SubjectProgram(peers[1], identity.ProofBound)
	if err != nil {
		t.Fatal(err)
	}
	caller := inference.Subject{Account: r.owner, Program: issuer}
	if err := r.policy.Set(rwire.Subject{Account: caller.Account, Program: caller.Program}, inference.ActionKeyIssue, credentials.ResourceAccount, true); err != nil {
		t.Fatal(err)
	}
	// The person has let this Python use the local model server: a key for
	// the script host is minted at once, with the warning (ruling 40
	// addendum, point 3).
	models := router.New()
	models.SetHosts(&router.Host{Name: "fixture"})
	if err := r.policy.Set(rwire.Subject{Account: r.owner, Program: family}, inference.ActionComplete, inference.ResourceHost("fixture"), true); err != nil {
		t.Fatal(err)
	}
	o := &inferenceOperator{dir: t.TempDir(), credentials: c, router: models, keys: keyIndex{Version: 1}, report: func(err error) { t.Errorf("operator: %v", err) }}
	ctx := context.Background()
	issued := o.IssueKey(ctx, caller, python, "")
	if issued.Outcome != iwire.EditOutcomeApplied || issued.Record == nil || issued.Record.Program != family || issued.Key == "" {
		t.Fatalf("IssueKey for the packaged python: %+v", issued)
	}
	_, warning, ok := asks.ScriptHostWarning(family, asks.Publisher{})
	if !ok || issued.Reason != warning {
		t.Fatalf("the key's reason is %q, want the script-host warning %q", issued.Reason, warning)
	}
	if _, word := o.verifyKey(context.Background(), bound, issued.Key); word != gateway.KeyVerified {
		t.Fatalf("the packaged caller's key: %s", word)
	}
	byPath := inference.Subject{Account: bound.Account, Program: python}
	if _, word := o.verifyKey(context.Background(), byPath, issued.Key); word != gateway.KeyWrongProgram {
		t.Fatalf("the key presented by the image path: %s", word)
	}
	// A key for the family itself is the same program's: a second one is a
	// conflict while the first is active.
	if again := o.IssueKey(ctx, caller, family, ""); again.Outcome != iwire.EditOutcomeConflict {
		t.Fatalf("a second key for the family: %+v", again)
	}
}

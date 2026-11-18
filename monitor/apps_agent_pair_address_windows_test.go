//go:build oa_identitytest && windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	wire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A host whose programs the asking side names by their package: a pick on the
// joined row is saved under each program's address, and the asking side finds
// exactly these rules. A Block saved under the host's package address shows
// the two rows.
func TestJoinedRowSavesUnderEachProgramsAddress(t *testing.T) {
	own(t)
	root := t.TempDir()
	const full = "Fixture.Host_1.0.0.0_x64__2p2nqsd0c76g0"
	folder := filepath.Join(root, "WindowsApps", full)
	hostPath := filepath.Join(folder, "app", "host.exe")
	if err := os.MkdirAll(filepath.Dir(hostPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hostPath, []byte("MZ fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	peers := identity.IdentityTestPeers(t, identity.IdentityTestFacts{Path: hostPath, Package: full, PackageRoot: folder})
	asked, err := identity.SubjectProgram(peers[0], identity.ProofBound)
	if err != nil || asked != "msix:Fixture.Host_2p2nqsd0c76g0" {
		t.Fatalf("the asking side names the host %q: %v", asked, err)
	}
	var allow, outage atomic.Bool
	allow.Store(true)
	policy := panelRightsRuntime(t, &allow, &outage)
	const account = "pair-account"
	helperPath := filepath.Join(root, "helper", "drafts-helper.exe")
	savedPairs, savedHosts := agentPairsOf, agentHostsOf
	t.Cleanup(func() { agentPairsOf, agentHostsOf = savedPairs, savedHosts })
	agentPairsOf = func(context.Context) []agentPair { return []agentPair{{helper: helperPath, host: hostPath}} }
	agentHostsOf = func(context.Context) map[string]string { return map[string]string{"drafts-helper": "drafts"} }
	h := (&servicePanel{}).handler("test-key")
	list := func() wire.PolicyPage {
		r := panelRequest(t, h, "/rights?cursor=", nil)
		return decodePanel[wire.PolicyPage](t, r.Code, r.Body.Bytes())
	}
	rows := func() int {
		return len(mergeAgentHostRows(t.Context(), []appsRegistration{
			{Name: "drafts-helper", Program: helperPath, Title: "OpenAbstractions for Drafts", Role: "application"},
			{Name: "drafts", Program: hostPath, Title: "Drafts", Role: "application"},
		}, func(a, b appsRegistration) bool { return pairAgrees(t.Context(), account, agentPair{helper: a.Program, host: b.Program}) }))
	}
	r := panelRequest(t, h, "/rights", rightsEdit{Edit: "set", Revision: list().Revision, Account: account, Program: hostPath, Action: panelRightsAction, Resource: "sha256:one", Permit: true})
	if got := decodePanel[wire.PolicyEdit](t, r.Code, r.Body.Bytes()); got.Outcome != wire.PolicyEditOutcomeApplied {
		t.Fatalf("pick: %+v", got)
	}
	var subjects []string
	for _, rule := range list().Rules {
		subjects = append(subjects, rule.Subject.Program)
	}
	slices.Sort(subjects)
	want := []string{identity.CanonicalProgramPath(helperPath), asked}
	slices.Sort(want)
	if !slices.Equal(subjects, want) {
		t.Fatalf("saved subjects %q, want %q", subjects, want)
	}
	if got := policy.Decide(wire.Subject{Account: account, Program: asked}, panelRightsAction, "sha256:one").Outcome.String(); got != "permitted" {
		t.Fatalf("the asking side finds the host's rule: %s", got)
	}
	if n := rows(); n != 1 {
		t.Fatalf("equal answers: %d rows", n)
	}
	if err := policy.Set(wire.Subject{Account: account, Program: asked}, panelRightsAction, "sha256:two", false); err != nil {
		t.Fatal(err)
	}
	if n := rows(); n != 2 {
		t.Fatalf("a Block under the host's package address: %d rows", n)
	}
}

// A rule of 0.9.0's kind, saved under the program's path, is shown and is
// removed by the Panel under that path; the rule under the program's address
// on the same target stays. A change of an old path rule from Allow to Block
// changes that rule and saves no second one under the address.
func TestOldPathRuleIsEditedUnderItsPath(t *testing.T) {
	own(t)
	root := t.TempDir()
	const full = "Fixture.Host_1.0.0.0_x64__2p2nqsd0c76g0"
	folder := filepath.Join(root, "WindowsApps", full)
	hostPath := filepath.Join(folder, "app", "host.exe")
	if err := os.MkdirAll(filepath.Dir(hostPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hostPath, []byte("MZ fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	peers := identity.IdentityTestPeers(t, identity.IdentityTestFacts{Path: hostPath, Package: full, PackageRoot: folder})
	address, err := identity.SubjectProgram(peers[0], identity.ProofBound)
	if err != nil || address != "msix:Fixture.Host_2p2nqsd0c76g0" {
		t.Fatalf("the asking side names the host %q: %v", address, err)
	}
	var allow, outage atomic.Bool
	allow.Store(true)
	policy := panelRightsRuntime(t, &allow, &outage)
	savedPairs := agentPairsOf
	t.Cleanup(func() { agentPairsOf = savedPairs })
	agentPairsOf = func(context.Context) []agentPair { return nil }
	const account = "old-account"
	pathSubject := wire.Subject{Account: account, Program: hostPath}
	addressSubject := wire.Subject{Account: account, Program: address}
	if err := policy.Set(pathSubject, panelRightsAction, "sha256:one", true); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(addressSubject, panelRightsAction, "sha256:one", true); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(pathSubject, panelRightsAction, "sha256:two", true); err != nil {
		t.Fatal(err)
	}
	h := (&servicePanel{}).handler("test-key")
	list := func() wire.PolicyPage {
		r := panelRequest(t, h, "/rights?cursor=", nil)
		return decodePanel[wire.PolicyPage](t, r.Code, r.Body.Bytes())
	}
	held := func(program, resource string) []bool {
		var permits []bool
		for _, rule := range list().Rules {
			if rule.Subject.Account == account && rule.Resource == resource && identity.SameSubjectProgram(rule.Subject.Program, program) {
				permits = append(permits, rule.Permit)
			}
		}
		return permits
	}
	if got := held(hostPath, "sha256:one"); len(got) != 1 {
		t.Fatalf("the old path rule is shown %d times", len(got))
	}
	r := panelRequest(t, h, "/rights", rightsEdit{Edit: "revoke", Revision: list().Revision, Account: account, Program: hostPath, Action: panelRightsAction, Resource: "sha256:one"})
	if got := decodePanel[wire.PolicyEdit](t, r.Code, r.Body.Bytes()); got.Outcome != wire.PolicyEditOutcomeApplied {
		t.Fatalf("remove: %+v", got)
	}
	if got := held(hostPath, "sha256:one"); len(got) != 0 {
		t.Fatalf("the old path rule stays after Remove: %v", got)
	}
	if got := held(address, "sha256:one"); len(got) != 1 {
		t.Fatalf("the rule under the address: %v", got)
	}
	r = panelRequest(t, h, "/rights", rightsEdit{Edit: "set", Revision: list().Revision, Account: account, Program: hostPath, Action: panelRightsAction, Resource: "sha256:two", Permit: false})
	if got := decodePanel[wire.PolicyEdit](t, r.Code, r.Body.Bytes()); got.Outcome != wire.PolicyEditOutcomeApplied {
		t.Fatalf("block: %+v", got)
	}
	if got := held(hostPath, "sha256:two"); !slices.Equal(got, []bool{false}) {
		t.Fatalf("the old path rule after Block: %v", got)
	}
	if got := held(address, "sha256:two"); len(got) != 0 {
		t.Fatalf("a second rule under the address: %v", got)
	}
}

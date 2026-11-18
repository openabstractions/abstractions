package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A helper update on a system with versioned helper images keeps every rule
// that names the helper by its registered name, once the new image proves
// the declared signer through the shared proof and carries the runtime's
// own signer. An unsigned new image
// proves nothing and the rule stays on the earlier name; a proven carry
// takes it off the earlier name. The system's
// signature reader and helper names are stand-ins, so this runs on every
// system.
func TestHelperUpdateKeepsRulesThatNameItOnEverySystem(t *testing.T) {
	const signer = "publisher:ABCDE12345/com.example.helper"
	oldName, newName := "example-helper-"+strings.Repeat("a", 32), "example-helper-"+strings.Repeat("b", 32)
	dir := t.TempDir()
	from, to := filepath.Join(dir, oldName+strings.Repeat("a", 32)), filepath.Join(dir, newName+strings.Repeat("b", 32))
	for _, p := range []string{from, to} {
		if err := os.WriteFile(p, []byte("helper"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name    string
		trusted bool
		ours    bool
		carried bool
	}{{"signed", true, true, true}, {"unsigned", false, true, false}, {"not the runtime's signer", true, false, false}} {
		t.Run(c.name, func(t *testing.T) {
			run, policy := receiverPathRun(t)
			ctx, f := run.ctx, run.f
			path, signature, names, ours := agentHostPath, agentHostSignature, hostApplicationName, hostRuntimeSigned
			hostRuntimeSigned = func(string) bool { return c.ours }
			agentHostPath = func(declared string) (string, bool) { return declared, true }
			agentHostSignature = func(*os.File) (identity.Code, identity.Proof, string, error) {
				return identity.Code{Trusted: c.trusted, TeamAnchored: c.trusted, TeamID: "ABCDE12345", Product: "com.example.helper"}, identity.ProofBound, "", nil
			}
			hostApplicationName = func(leaf string) (string, string) {
				for _, n := range []string{oldName, newName} {
					if strings.HasPrefix(leaf, n) {
						return n, "example-helper"
					}
				}
				return "", ""
			}
			t.Cleanup(func() {
				agentHostPath, agentHostSignature, hostApplicationName, hostRuntimeSigned = path, signature, names, ours
			})
			if err := policy.RegisterAction(grants.ApplicationMessageAction); err != nil {
				t.Fatal(err)
			}
			if err := policy.Set(f.panel, grants.ApplicationMessageAction, "app:"+oldName, true); err != nil {
				t.Fatal(err)
			}
			f.a.rights.agentHostCarried(ctx, agentHostCarry{name: "drafts", before: testAgentHost(signer, "", from), after: testAgentHost(signer, "", to)})
			got := policy.ReadRule(f.panel, grants.ApplicationMessageAction, "app:"+newName)
			carried := got.Outcome == rwire.RuleReadOutcomeFound && got.Record != nil && got.Record.Rule.Permit
			if carried != c.carried {
				t.Fatalf("the rule that names the helper carried %v, want %v: %+v", carried, c.carried, got)
			}
			// A proven carry takes the rule off the earlier name, which no
			// app declares any more; otherwise it stays there.
			if kept := policy.ReadRule(f.panel, grants.ApplicationMessageAction, "app:"+oldName).Outcome == rwire.RuleReadOutcomeFound; kept == c.carried {
				t.Fatalf("the rule on the earlier name stayed %v after a carry of %v", kept, c.carried)
			}
		})
	}
}

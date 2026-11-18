package main

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/grants"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A removed receiving app's rule whose revoke failed counts for nothing in
// the served decision, whatever case the registration spelled its program in.
func TestReviewPendingReceiverRemovalWithholdsTheServedDecision(t *testing.T) {
	for _, spell := range []struct {
		name string
		f    func(string) string
	}{{"same", func(s string) string { return s }}, {"upper", strings.ToUpper}} {
		t.Run(spell.name, func(t *testing.T) {
			r := fullToolsRuntime(t)
			rights := r.f.run.f.a.rights
			rights.fullTools = &fullToolsRemovals{record: &appliedEffects{path: filepath.Join(t.TempDir(), "full-tools-removals.json"), keepAll: true}}
			subject := rwire.Subject{Account: r.f.otherSubject.Account, Program: r.f.otherProgram}
			if err := rights.policy.Set(subject, grants.ApplicationMessageFullToolsAction, "app:native-agent", true); err != nil {
				t.Fatal(err)
			}
			saved := revokeFullToolsRule
			revokeFullToolsRule = func(*runtimeRights, rwire.Subject, string, string) error { return errors.New("revoke failed") }
			t.Cleanup(func() { revokeFullToolsRule = saved })
			rights.forgetFullToolsOf(spell.f(subject.Program))
			if got := rights.fullTools.listed(); len(got) != 1 {
				t.Fatalf("listed %q", got)
			}
			if got := rights.policy.Decide(subject, grants.ApplicationMessageFullToolsAction, "app:native-agent").Outcome; got == rwire.DecisionOutcomePermitted {
				t.Fatalf("a removed receiving app's rule still permits while its removal is listed (program %q, listed %q)", subject.Program, rights.fullTools.listed())
			}
		})
	}
}

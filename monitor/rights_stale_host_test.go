package main

import (
	"context"
	"testing"

	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

type staleExplainer rwire.DecisionOutcome

func (e staleExplainer) ExplainForContext(context.Context, rightsclient.Subject, string, string) (rwire.DecisionExplanation, error) {
	return rwire.DecisionExplanation{Outcome: rwire.DecisionOutcome(e)}, nil
}

// The owner's Panel listed OpenCode's model host permit, bound to the
// registration the upgrade retired, as Allowed while Rights read
// not_granted. A serving host's Allow that decides nothing reads as stale.
// A host the registry turned off keeps the person's Allow.
func TestPanelMarksAHostAllowThatDecidesNothing(t *testing.T) {
	row := func() policyRuleView {
		return policyRuleView{Action: "abstraction.inference/complete", Resource: "host:modelhost", Permit: true}
	}
	serving := func(name string) bool { return name == "modelhost" }
	off := func(string) bool { return false }
	for name, tc := range map[string]struct {
		outcome rwire.DecisionOutcome
		serving func(string) bool
		stale   bool
	}{
		"changed registration": {rwire.DecisionOutcomeNotGranted, serving, true},
		"current registration": {rwire.DecisionOutcomePermitted, serving, false},
		"host turned off":      {rwire.DecisionOutcomeNotGranted, off, false},
	} {
		r := row()
		staleHosts{explain: staleExplainer(tc.outcome), serving: tc.serving}.mark(t.Context(), &r)
		if r.Stale != tc.stale {
			t.Errorf("%s: stale %v", name, r.Stale)
		}
	}
}

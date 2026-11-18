package main

import (
	"path/filepath"
	"testing"

	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A confirmed or elevated removal or Never of an answer's permit reaches
// the copy a carry made of it, as the Panel window's own edit does.
func TestElevatedRemovalReachesTheCarriedCopy(t *testing.T) {
	for _, never := range []bool{false, true} {
		c, r := changeGateUnit(t, false)
		const action = "example.app/use"
		if err := r.policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
		app := rwire.Subject{Account: r.owner, Program: filepath.Join(t.TempDir(), "app.exe")}
		agent := rwire.Subject{Account: r.owner, Program: filepath.Join(t.TempDir(), "agent.exe")}
		by := rwire.Subject{Account: r.owner, Program: filepath.Join(t.TempDir(), "operator.exe")}
		snapshot, err := r.policy.OperatorSnapshot()
		if err != nil {
			t.Fatal(err)
		}
		admit := func() error { return nil }
		permit := true
		if edit, err := r.policy.ChangeRules(snapshot.Revision, []rwire.PolicyRule{{Subject: app, Action: action, Resource: "form-a", Permit: true}}, rights.RuleEdit{Permit: &permit, By: agent, QuestionID: "q-1"}, admit); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
			t.Fatalf("answer: %+v %v", edit, err)
		}
		if carried, err := r.policy.CarryRules(t.Context(), []rights.RuleCarry{{Subject: app, Action: action, To: "form-b", Permits: []string{"form-a"}}}, rights.RuleEdit{By: by, Why: rights.CarryWhy}, admit); err != nil || len(carried) != 1 {
			t.Fatalf("carry: %+v %v", carried, err)
		}
		change := rwire.PolicyChange{Kind: rwire.ChangeKindRevokeRule, Rule: &rwire.PolicyRule{Subject: app, Action: action, Resource: "form-a"}}
		if never {
			change = rwire.PolicyChange{Kind: rwire.ChangeKindSetRule, Rule: &rwire.PolicyRule{Subject: app, Action: action, Resource: "form-a", Permit: false}}
		}
		if result, _, _, _ := c.apply(t.Context(), by, change); result.State.Outcome != rwire.ChangeRequestOutcomeApplied {
			t.Fatalf("never %v: %+v", never, result.State)
		}
		if d := r.policy.Decide(app, action, "form-b"); d.Outcome == rwire.DecisionOutcomePermitted {
			t.Fatalf("never %v: the carried copy stayed", never)
		}
	}
}

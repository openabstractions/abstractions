package main

import (
	"testing"

	credentials "github.com/openabstractions/abstraction-credentials/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A Block on every saved key arrives while the first-use question is open.
// The person's Allow, saved by the runtime under its deferred change,
// answers conflict naming that Block, and the rights state keeps its revision.
func TestGroupBlockMakesPanelAllowConflictThroughRuntime(t *testing.T) {
	r, a, book := inputAsks(t)
	definitions, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{Credentials: true})
	if err != nil {
		t.Fatal(err)
	}
	r.policy.Definitions = definitions
	subject := rwire.Subject{Account: r.owner, Program: askingProgram(t, "requester")}
	panel := rwire.Subject{Account: r.owner, Program: appProgram("Panel")}
	if id := a.admitPrepared(subject, nil, credentials.ActionApply, "credential:deepseek"); id == "" {
		t.Fatal("no first-use question")
	}
	records, _, err := book.ApplicationHistory()
	if err != nil || len(records) != 1 {
		t.Fatal(records, err)
	}
	selection, err := definitions.PrepareSelection(rwire.PermissionSelection{Permission: rwire.PermissionKey{Action: credentials.ActionApply, ResourceProfile: credentials.ScopedUseResourceProfile}, Selector: rwire.ResourceSelector{Kind: rwire.ResourceSelectorKindAll}})
	if err != nil {
		t.Fatal(err)
	}
	revision, _, err := r.policy.SelectorSnapshotContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	block, err := r.policy.SetSelectorRuleContext(t.Context(), revision, rwire.SelectorRule{Subject: subject, Selection: selection}, rights.RuleEdit{By: panel, Why: "group Block"}, func() error { return nil })
	if err != nil || block.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatal("group Block", block, err)
	}
	if d := r.policy.Decide(subject, credentials.ActionApply, "credential:deepseek"); d.Outcome != rwire.DecisionOutcomeDenied {
		t.Fatal("the group Block does not refuse the exact resource", d)
	}
	before, _, err := r.policy.SelectorSnapshotContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	answered, err := grants.AnswerQuestion(t.Context(), pendingQuestion{book: book}, policyRules{policy: r.policy, by: panel, asks: a}, r.owner, records[0].ID, "allow")
	if err != nil || answered.Edit == nil {
		t.Fatalf("answer: %+v %v", answered, err)
	}
	if answered.Edit.Outcome != rwire.PolicyEditOutcomeConflict || answered.Edit.Current == nil || answered.Edit.Current.Permit || answered.Edit.Current.Subject != subject {
		t.Fatalf("the Allow over a group Block: %+v current %+v", answered.Edit, answered.Edit.Current)
	}
	after, _, err := r.policy.SelectorSnapshotContext(t.Context())
	if err != nil || after != before {
		t.Fatal("the rights file changed under a group Block")
	}
	if d := r.policy.Decide(subject, credentials.ActionApply, "credential:deepseek"); d.Outcome != rwire.DecisionOutcomeDenied {
		t.Fatal("the group Block did not stay", d)
	}
}

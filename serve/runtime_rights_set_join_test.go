package main

import (
	"testing"

	"github.com/openabstractions/abstraction-facade/go/client"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A pending set joins only the identical set: a set with other permits is
// a new request and a new question, and its reply names its own permits.
func TestDifferentSetIsItsOwnRequest(t *testing.T) {
	g := startChangeGate(t, 0)
	bin := probeBinary(t)
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	operator, err := client.New(g.options.endpoint).ResolveRightsOperator(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	subject := rightswire.Subject{Account: probeSelf().Account, Program: bin}
	set := func(resource string) rightswire.SetRulesChange {
		return rightswire.SetRulesChange{Rules: []rightswire.PolicyRule{{Subject: subject, Action: host.ModelLookupAction, Resource: resource, Permit: true}}}
	}
	a, err := operator.RequestSetRulesContext(ctx, set("hf"), 0)
	if err != nil || a.State.Outcome != rightswire.ChangeRequestOutcomePending {
		t.Fatalf("set A: %v %+v", err, a)
	}
	b, err := operator.RequestSetRulesContext(ctx, set("ollama"), 0)
	if err != nil || b.State.Outcome != rightswire.ChangeRequestOutcomePending {
		t.Fatalf("set B: %v %+v", err, b)
	}
	if b.State.ID == a.State.ID {
		t.Fatalf("set B joined set A's request %s: %+v", a.State.ID, b.Change)
	}
	if b.Change == nil || len(b.Change.Rules) != 1 || b.Change.Rules[0].Resource != "ollama" {
		t.Fatalf("set B's reply names other permits: %+v", b.Change)
	}
	if n := g.pendingChangeQuestions(t); n != 2 {
		t.Fatalf("two different sets raised %d questions", n)
	}
}

// An exempt caller's set applies at once; afterwards every reader decodes:
// ListChangeRequests holds no set, ObserveChangeRequest reads the set with
// no change, and ListSetRulesRequests lists it.
func TestExemptSetLeavesEveryReaderWhole(t *testing.T) {
	g := startChangeGate(t, 0)
	bin := probeBinary(t)
	g.elevated.Store(true)
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	operator, err := client.New(g.options.endpoint).ResolveRightsOperator(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	subject := rightswire.Subject{Account: probeSelf().Account, Program: bin}
	applied, err := operator.RequestSetRulesContext(ctx, rightswire.SetRulesChange{Rules: []rightswire.PolicyRule{
		{Subject: subject, Action: host.ModelLookupAction, Resource: "hf", Permit: true}}}, 0)
	if err != nil || applied.State.Outcome != rightswire.ChangeRequestOutcomeApplied || applied.State.ID == "" {
		t.Fatalf("the exempt set: %v %+v", err, applied)
	}
	page, err := operator.ListChangeRequestsContext(ctx)
	if err != nil || page.Outcome != rightswire.PolicyPageOutcomePage || len(page.Requests) != 0 {
		t.Fatalf("the change page after an exempt set: %v %+v", err, page)
	}
	state, err := operator.ObserveChangeRequestContext(ctx, applied.State.ID, 0)
	if err != nil || state.Outcome != rightswire.ChangeRequestOutcomeApplied || state.Change != nil {
		t.Fatalf("the exempt set's state: %v %+v", err, state)
	}
	sets, err := operator.ListSetRulesRequestsContext(ctx)
	if err != nil || len(sets.Requests) != 1 || sets.Requests[0].State.ID != applied.State.ID {
		t.Fatalf("the set page after an exempt set: %v %+v", err, sets)
	}
}

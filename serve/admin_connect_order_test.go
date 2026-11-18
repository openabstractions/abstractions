package main

import (
	"context"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The admin Connect entry answers only a name the rights decision leaves not
// granted, and only on the applications@3 manifest path.
func TestAdminConnectAnswersOnlyANotGrantedName(t *testing.T) {
	run := newSelfRegisteredRunWith(t, true)
	ctx, f := run.ctx, run.f
	r := f.a.rights
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	r.policy.Definitions = catalog
	if err := r.policy.RegisterAction(grants.ApplicationReceiveAction); err != nil {
		t.Fatal(err)
	}
	asked := 0
	r.adminConnectAnswer = func(context.Context, string) bool { asked++; return true }
	none := func() asks.Publisher { return asks.Publisher{} }

	// A Block the person set stands.
	blocked := f.comfy
	deny := false
	snapshot, err := r.policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if edit, err := r.policy.ChangeRule(snapshot.Revision, blocked, grants.ApplicationReceiveAction, "app:notes",
		rights.RuleEdit{Permit: &deny, By: r.self(), Why: "blocked by the person", Exact: true}, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("the Block: %+v %v", edit, err)
	}
	if got := r.receiveGrant(ctx, blocked, none, "notes", identity.Code{}, identity.ProofUnsigned); got != "name" {
		t.Fatalf("a blocked name answered %q", got)
	}
	if asked != 0 {
		t.Fatal("the admin entry was consulted against the person's Block")
	}

	// A name nobody decided is the entry's to answer.
	if got := r.receiveGrant(ctx, blocked, none, "journal", identity.Code{}, identity.ProofUnsigned); got != "" || asked != 1 {
		t.Fatalf("a not-granted name with an admin entry answered %q after %d answers", got, asked)
	}
	if err := r.grantAdminConnectName(blocked, "journal"); err != nil {
		t.Fatal(err)
	}
	if got := r.decide(ctx, blocked, grants.ApplicationReceiveAction, "app:journal"); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the administrator's answer wrote no permit: %v", got.Outcome)
	}

	// The directory's answer stands only on the manifest path.
	d := &applicationDirectory{dir: t.TempDir()}
	if d.adminConnectAnswer(ctx, f.comfy.Program) {
		t.Fatal("an admin entry answered a registration off the applications@3 manifest path")
	}
}

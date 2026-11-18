package main

import (
	identity "github.com/openabstractions/abstraction-identity"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
)

// A receiver name is authority across apps, and its check refuses when it
// cannot say yes. An app the person blocked from a name is refused it, also
// while another app holds the name and no registration names it. When
// rights cannot decide, a new name is refused and nobody is asked.
func TestReceiverNameRefusesBlockedAppsAndUndecidedNames(t *testing.T) {
	run := newSelfRegisteredRunWith(t, true)
	ctx, d, f := run.ctx, run.d, run.f
	d.receiveGrant = f.a.rights.receiveGrant
	f.a.rights.firstUse = f.a.admitFirstUse
	policy := f.a.rights.policy
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	policy.Definitions = catalog
	if err := policy.RegisterAction(grants.ApplicationReceiveAction); err != nil {
		t.Fatal(err)
	}
	// The holder's permit stands; no registration holds the name.
	if err := policy.Set(f.comfy, grants.ApplicationReceiveAction, "app:notes", true); err != nil {
		t.Fatal(err)
	}
	rival := f.lemonade
	if err := policy.Set(rival, grants.ApplicationReceiveAction, "app:notes", false); err != nil {
		t.Fatal(err)
	}
	if r := d.register(ctx, rival, wire.ApplicationDescriptor{Name: "notes", Program: rival.Program, Title: "Notes", StartGuidance: "Open"}); r.Outcome != wire.ApplicationOutcomeForbidden || r.Reason != "name" {
		t.Fatalf("a blocked app took another app's name: %+v", r)
	}
	policy.Close()
	if refusal := f.a.rights.receiveGrant(ctx, rival, nil, "drafts", identity.Code{}, identity.ProofUnsigned); refusal != "name" {
		t.Fatal("a name rights could not decide was granted")
	}
	if q := receiveQuestions(run, rival.Program, "drafts"); len(q) != 0 {
		t.Fatalf("an undecided name asked: %v", q)
	}
}

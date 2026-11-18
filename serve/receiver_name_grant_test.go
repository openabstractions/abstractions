package main

import (
	asks "github.com/openabstractions/abstraction-asks/go"
	identity "github.com/openabstractions/abstraction-identity"
	"path/filepath"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// receiveQuestions lists the open first-use questions asking whether
// program receives messages as name.
func receiveQuestions(run *selfRegisteredRun, program, name string) []string {
	var ids []string
	for _, r := range run.f.a.book.List(true) {
		if r.Key == asks.FirstUseKey && strings.Contains(r.Text, program) &&
			strings.HasSuffix(r.Text, grants.ApplicationReceiveAction+" on app:"+name) {
			ids = append(ids, r.ID)
		}
	}
	return ids
}

// A receiver name is the person's grant. The first registration asks once
// and the answer is the exclusive permit; the same app registering again
// asks nothing; a second app is refused the held name before any question;
// and Remove in Rights frees the name for the next app's question.
func TestReceiverNameIsThePersonsGrant(t *testing.T) {
	run := newSelfRegisteredRunWith(t, true)
	ctx, d, f := run.ctx, run.d, run.f
	d.receiveGrant = f.a.rights.receiveGrant
	f.a.rights.firstUse = f.a.admitFirstUse
	policy := f.a.rights.policy
	// The runtime loads its policy with the compiled definitions
	// (runtimeRights.configure); this fixture's policy is loaded bare.
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	policy.Definitions = catalog
	if err := policy.RegisterAction(grants.ApplicationReceiveAction); err != nil {
		t.Fatal(err)
	}
	if !policy.Definitions.Exclusive(grants.ApplicationReceiveAction) {
		t.Fatal("the runtime's definitions do not make the receiver name exclusive")
	}
	notes := wire.ApplicationDescriptor{Name: "notes", Program: f.comfy.Program, Title: "Notes", StartGuidance: "Open"}
	if r := d.register(ctx, f.comfy, notes); r.Outcome != wire.ApplicationOutcomeForbidden || r.Reason != receiveNamePending {
		t.Fatalf("a new name registered before the answer: %+v", r)
	}
	if _, ok := d.descriptors["notes"]; ok {
		t.Fatal("the unanswered name was registered")
	}
	asked := receiveQuestions(run, f.comfy.Program, "notes")
	if len(asked) != 1 {
		t.Fatalf("the first registration asked %d questions", len(asked))
	}
	answer(t, f, asked[0], "allow")
	snapshot, err := policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := f.a.applyOperatorAllow(ctx, f.a.rights.self(), snapshot.Revision, asked[0], func() error { return nil }); err != nil || out.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatal(out, err)
	}
	if got := f.a.rights.decide(ctx, f.comfy, grants.ApplicationReceiveAction, "app:notes"); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the answer wrote no permit: %v", got.Outcome)
	}
	if r := d.register(ctx, f.comfy, notes); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the app's retry after Allow was refused: %+v", r)
	}
	if again := receiveQuestions(run, f.comfy.Program, "notes"); len(again) != 0 {
		t.Fatalf("the holder was asked again: %v", again)
	}
	rival := f.lemonade
	if r := d.register(ctx, rival, wire.ApplicationDescriptor{Name: "notes", Program: rival.Program, Title: "Notes", StartGuidance: "Open"}); r.Outcome != wire.ApplicationOutcomeForbidden || r.Reason != "name" {
		t.Fatalf("a second app took the held name: %+v", r)
	}
	if q := receiveQuestions(run, rival.Program, "notes"); len(q) != 0 {
		t.Fatalf("the refused app raised a question: %v", q)
	}
	if err := policy.Set(rival, grants.ApplicationReceiveAction, "app:notes", true); err == nil {
		t.Fatal("rights wrote a second holder's permit")
	}
	// A holder whose program file is renamed or gone keeps its name.
	gone := rwire.Subject{Account: f.comfy.Account, Program: filepath.Join(t.TempDir(), "renamed.exe")}
	if err := policy.Set(gone, grants.ApplicationReceiveAction, "app:drafts", true); err != nil {
		t.Fatal(err)
	}
	if refusal := f.a.rights.receiveGrant(ctx, rival, nil, "drafts", identity.Code{}, identity.ProofUnsigned); refusal != "name" {
		t.Fatalf("a holder with a missing file lost its name: %q", refusal)
	}
	if err := policy.Revoke(f.comfy, grants.ApplicationReceiveAction, "app:notes"); err != nil {
		t.Fatal(err)
	}
	if refusal := f.a.rights.receiveGrant(ctx, rival, nil, "notes", identity.Code{}, identity.ProofUnsigned); refusal != receiveNamePending {
		t.Fatalf("a removed name stayed held: %q", refusal)
	}
	if q := receiveQuestions(run, rival.Program, "notes"); len(q) != 1 {
		t.Fatalf("the freed name asked %d questions", len(q))
	}
}

// Removing an app's registration, as its uninstall does, frees its receiver
// name and keeps every other rule the app holds.
func TestRemovedRegistrationFreesItsReceiverName(t *testing.T) {
	run := newSelfRegisteredRunWith(t, true)
	ctx, d, f := run.ctx, run.d, run.f
	policy := f.a.rights.policy
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	policy.Definitions = catalog
	if err := policy.RegisterAction(grants.ApplicationReceiveAction); err != nil {
		t.Fatal(err)
	}
	d.receiveReleased = f.a.rights.releaseReceiveName
	notes := wire.ApplicationDescriptor{Name: "notes", Program: f.comfy.Program, Title: "Notes", StartGuidance: "Open"}
	if r := d.register(ctx, f.comfy, notes); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	if err := policy.Set(f.comfy, grants.ApplicationReceiveAction, "app:notes", true); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(f.comfy, ActionApplicationRegisterSelf, "account", true); err != nil {
		t.Fatal(err)
	}
	if r := d.remove(ctx, f.panel, "notes"); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	if got := policy.ReadRule(f.comfy, grants.ApplicationReceiveAction, "app:notes"); got.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatal("the removed app kept its receiver name")
	}
	if got := policy.ReadRule(f.comfy, ActionApplicationRegisterSelf, "account"); got.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("the removed app lost its other rule: %v", got.Outcome)
	}
}

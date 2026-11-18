package main

import (
	"testing"

	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// An operator Allow an earlier run recorded and never saved is completed by
// the next start: the rule is written with the recorded operator as its
// setter, and the app's next decision is permitted with no new question.
func TestStartCompletesARecordedAllow(t *testing.T) {
	const action, resource = "abstraction.model/lookup", "hf"
	f := newOperatorAllowFixture(t, []string{action})
	recorded := f.question(t, action, resource)
	if _, outcome, err := f.a.book.AnswerLegacyApplicationAs(recorded.ID, "allow", true, f.panel.Program, nil); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	f.reload(t, []string{action})
	if err := f.a.withdrawStale(); err != nil {
		t.Fatal(err)
	}
	stop := f.a.followRights(t.Context())
	defer stop()
	flight := waitAllowFlight(t, f.a, recorded.ID)
	if saved, err := f.a.rights.policy.AppliedFirstUseAllow(recorded.ID); err != nil || !saved {
		t.Fatalf("not completed at start: %+v %v %v", flight, saved, err)
	}
	if record, found, err := f.a.book.ApplicationRecord(recorded.ID); err != nil || !found || record.Option != "allow" {
		t.Fatalf("the recorded Allow is gone: %t %v", found, err)
	}
	if d := f.a.rights.policy.Decide(f.target, action, resource); d.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("decision after start: %+v", d)
	}
	if again := f.a.admit(t.Context(), f.target, nil, action, resource); again != "" {
		t.Fatalf("a new question after start: %q", again)
	}
}

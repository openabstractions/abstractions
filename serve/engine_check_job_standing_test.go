package main

import (
	"testing"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
	inference "github.com/openabstractions/abstraction-inference/go"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A job submit permit written with engine check's reason for a runtime image
// stands without a bound peer on engine check's own runtime alone. On any
// other runtime the same reason text keeps it to the serving runtime, as every
// runtime-written permit is, and on the check's runtime it covers job submit
// and nothing else.
func TestEngineCheckJobPermitStandsOnTheChecksRuntimeAlone(t *testing.T) {
	r := testRights(t, t.TempDir())
	if err := r.install([]string{host.JobSubmitAction, inference.ActionComplete}, nil); err != nil {
		t.Fatal(err)
	}
	image := rwire.Subject{Account: r.owner, Program: r.operators[0]}
	permit := true
	for _, target := range [][2]string{{host.JobSubmitAction, host.JobKindResource(inference.InferenceJobKind)}, {inference.ActionComplete, inference.ResourceHost("modelhost-video")}} {
		read := r.policy.ReadRule(image, target[0], target[1])
		if edit, err := r.policy.ChangeRuleContext(t.Context(), read.Revision, image, target[0], target[1],
			rights.RuleEdit{Permit: &permit, By: r.self(), Why: engineCheckWhy}, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
			t.Fatal(edit, err)
		}
	}
	decide := func() (rwire.DecisionOutcome, rwire.DecisionOutcome) {
		return r.decide(t.Context(), image, host.JobSubmitAction, host.JobKindResource(inference.InferenceJobKind)).Outcome,
			r.decide(t.Context(), image, inference.ActionComplete, inference.ResourceHost("modelhost-video")).Outcome
	}
	if submit, complete := decide(); submit != rwire.DecisionOutcomeNotGranted || complete != rwire.DecisionOutcomeNotGranted {
		t.Fatalf("a person's runtime: job submit %s, complete %s; want not_granted for both", submit, complete)
	}
	r.engineCheck = true
	if submit, complete := decide(); submit != rwire.DecisionOutcomePermitted || complete != rwire.DecisionOutcomeNotGranted {
		t.Fatalf("engine check's runtime: job submit %s, complete %s; want permitted and not_granted", submit, complete)
	}
}

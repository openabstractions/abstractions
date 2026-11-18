package main

import (
	"os"
	"path/filepath"
	"testing"

	inference "github.com/openabstractions/abstraction-inference/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestInferenceRightsRecoveryObservesRestoredPolicy(t *testing.T) {
	dir := t.TempDir()
	r := testRights(t, dir)
	t.Cleanup(r.close)
	const action = inference.ActionComplete
	resource := inference.ResourceHost("fixture")
	subject := rwire.Subject{Account: r.owner, Program: standingProgram(t, dir)}
	if err := r.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.policy.Set(subject, action, resource, false); err != nil {
		t.Fatal(err)
	}
	r.policy.StateRequired = true
	previous := filepath.Join(dir, "retained-decisions.json")
	if err := os.Rename(r.path, previous); err != nil {
		t.Fatal(err)
	}
	if err := policyChangedOutside(t, r.policy); err == nil {
		t.Fatal("the moved required policy read as present")
	}
	recovery, stop := startInferenceRightsRecovery(r, nil)
	t.Cleanup(stop)
	wait := recovery.beforeDecision()
	if got := r.policy.DecideContext(t.Context(), subject, action, resource); got.Outcome != rwire.DecisionOutcomeUnavailable {
		t.Fatalf("missing required policy decided: %v", got.Outcome)
	}
	if err := os.Rename(previous, r.path); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	if !wait.AwaitRightsChange(ctx, true, nil) {
		t.Fatal("restoring the policy did not wake the pre-read event generation")
	}
	if got := r.policy.DecideContext(ctx, subject, action, resource); got.Outcome != rwire.DecisionOutcomeDenied {
		t.Fatalf("restoring the policy did not retain the saved Block: %v", got.Outcome)
	}
}

func TestInferenceRightsRecoveryStopWinsAnAlreadyPublishedChange(t *testing.T) {
	bindings := &runtimeHostBindings{}
	recovery, stop := startInferenceRightsRecovery(&runtimeRights{}, bindings)
	wait := recovery.beforeDecision()
	bindings.hostBindingPublished()
	stop()
	if wait.AwaitRightsChange(t.Context(), true, nil) {
		t.Fatal("stopped recovery owner reported a wake")
	}
}

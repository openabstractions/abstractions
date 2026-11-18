package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	inference "github.com/openabstractions/abstraction-inference/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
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

type observeRightsContext struct{ context.Context }

func (observeRightsContext) ObserveRightsRecovery() {}

func TestDamagedHostDecideAndStandingDoNotWait(t *testing.T) {
	dir := t.TempDir()
	r := testRights(t, dir)
	t.Cleanup(r.close)
	const action = inference.ActionComplete
	const host = "damaged"
	resource := inference.ResourceHost(host)
	if err := r.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	bindings := &runtimeHostBindings{rights: r}
	bindings.current.Store(&hostBindingPublication{view: hostBindingView{host: {damaged: true}}, adopted: true})
	r.policy.CurrentHostBinding = bindings.currentHostBinding
	r.policy.HostDamaged = bindings.hostDamaged
	credentials := &runtimeCredentials{runtimeRights: r, hostBindings: bindings}
	recovery, stop := startInferenceRightsRecovery(r, bindings)
	defer stop()
	subject := inference.Subject{Account: r.owner, Program: standingProgram(t, dir)}
	ctx := observeRightsContext{enforce.WithExpectedHostBinding(t.Context(), host, "B1")}
	word, err := recovery.decide(ctx, credentials, subject, action, resource)
	if err != nil || word != rwire.DecisionOutcomeUnavailable.String() {
		t.Fatalf("damaged host decide = %q, %v", word, err)
	}
	refusal, err := recovery.standing(ctx, credentials, subject, host, "")
	var wait *inferenceRightsWait
	if errors.As(err, &wait) {
		t.Fatal("damaged host standing asked the caller to wait")
	}
	if refusal != "" || err == nil {
		t.Fatalf("damaged host standing = %q, %v", refusal, err)
	}
}

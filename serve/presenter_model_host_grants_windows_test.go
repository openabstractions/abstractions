//go:build windows

package main

import (
	"path/filepath"
	"testing"

	inference "github.com/openabstractions/abstraction-inference/go"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
)

// grantedApp binds the kept model host's Rights to the runtime's serving
// view and grants an app chat on it bound to the serving registration, as
// the person's first-use answer does.
func (k *keptModelHost) grantedApp(t *testing.T) rwire.Subject {
	t.Helper()
	p := k.registry.providers
	r := k.registry.operator.credentials.runtimeRights
	bindFixtureHostRights(t, p, r)
	k.run.d.hostBindingOwner.Store(p)
	app := rwire.Subject{Account: r.owner, Program: filepath.Join(t.TempDir(), "OpenCode.exe")}
	if err := r.policy.RegisterAction(inference.ActionComplete); err != nil {
		t.Fatal(err)
	}
	binding := k.servingBinding(t)
	rule := rwire.PolicyRule{Subject: app, Action: inference.ActionComplete, Resource: "host:modelhost", Permit: true}
	if wrote, err := r.policy.EnsureRules(t.Context(), []rwire.PolicyRule{rule}, rights.RuleEdit{By: rwire.Subject{Account: r.owner, Program: k.program}, Why: "asked at first use", HostBinding: binding}, t.Context().Err); err != nil || len(wrote) != 1 || !wrote[0] {
		t.Fatalf("grant: %v %v", wrote, err)
	}
	if !k.appBoundTo(t, app, binding) {
		t.Fatal("the granted app's permit is not bound to the serving registration")
	}
	return app
}

// appBoundTo reports whether app's chat permit decides for binding and for
// no other registration of the model host: an unbound permit decides for
// both.
func (k *keptModelHost) appBoundTo(t *testing.T, app rwire.Subject, binding string) bool {
	t.Helper()
	r := k.registry.operator.credentials.runtimeRights
	decide := func(expected string) rwire.DecisionOutcome {
		ctx := enforce.WithExpectedHostBinding(t.Context(), "modelhost", expected)
		return r.decide(ctx, app, inference.ActionComplete, "host:modelhost").Outcome
	}
	return decide(binding) == rwire.DecisionOutcomePermitted && decide(providerBindingPrefix+"other") != rwire.DecisionOutcomePermitted
}

func (k *keptModelHost) appDecision(t *testing.T, app rwire.Subject) rwire.DecisionOutcome {
	t.Helper()
	return k.registry.operator.credentials.runtimeRights.decide(t.Context(), app, inference.ActionComplete, "host:modelhost").Outcome
}

func (k *keptModelHost) servingBinding(t *testing.T) string {
	t.Helper()
	binding, _ := k.registry.providers.hostBindings.currentHostBinding("modelhost")
	return binding
}

// A widened re-registration of the kept model host records no carry: it
// waits for the person's Keep and its predecessor keeps serving with the
// app's grant.
func TestStandingCarryKeepsAnAppsModelHostGrant(t *testing.T) {
	t.Run("widened", func(t *testing.T) {
		k, presenter := upgradedModelHost(t)
		app := k.grantedApp(t)
		_, kept := k.facet(t)
		before := k.servingBinding(t)
		if out := k.reregister(t, presenter, withAnotherModel(kept)); out.Reason != "approval:pending" {
			t.Fatalf("the Presenter's widened re-registration: %+v", out)
		}
		b := k.registry.providers.hostBindings
		b.standingMu.Lock()
		carries := len(b.standing)
		b.standingMu.Unlock()
		if carries != 0 || k.servingBinding(t) != before {
			t.Fatalf("a widened re-registration carried: %d carries, serving %q, before %q", carries, k.servingBinding(t), before)
		}
		if got := k.appDecision(t, app); got != rwire.DecisionOutcomePermitted {
			t.Fatalf("the served predecessor lost the app's grant: %v", got)
		}
	})
}

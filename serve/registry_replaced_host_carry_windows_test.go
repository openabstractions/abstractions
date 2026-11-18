//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// An engine package update that changes the model host's registration keeps
// the person's Allow: the registry record holds the replaced binding, and the
// next runtime's first complete reconcile carries the Allow and clears the
// record. With running, the earlier runtime takes the new registration and
// reconciles it before it is stopped, as preview .38 does during Setup. A
// second start finds the Allow again. A Block stays in force.
func TestPackageUpdateCarriesHostAllowAtTheNextRuntime(t *testing.T) {
	for _, tc := range []struct {
		updates int
		running bool
	}{{1, false}, {2, false}, {1, true}, {2, true}} {
		updates := tc.updates
		t.Run(map[int]string{1: "one update", 2: "two updates"}[updates]+map[bool]string{false: "", true: " seen by the running runtime"}[tc.running], func(t *testing.T) {
			ctx := t.Context()
			c := newCarriedTakeover(t, "modelhost-waiting-0.9.1-23.json", true)
			if !c.p.takePackageNamesOver(ctx) {
				t.Fatal("the package did not take the model host over")
			}
			r := c.run.f.a.rights
			bindFixtureHostRights(t, c.p, r)
			before, known := c.p.hostBindings.currentHostBinding(modelHostName)
			if !known || before == "" {
				t.Fatal("the package's model host has no binding")
			}
			const action = inference.ActionComplete
			resource := inference.ResourceHost(modelHostName)
			allowed := c.subject(filepath.Join(t.TempDir(), "chat.exe"))
			blocked := c.subject(filepath.Join(t.TempDir(), "other.exe"))
			if err := r.install([]string{action}, nil); err != nil {
				t.Fatal(err)
			}
			if err := r.ensureAutomaticPermissions(ctx, []rwire.PolicyRule{{Subject: allowed, Action: action, Resource: resource, Permit: true}},
				rights.RuleEdit{By: r.self(), Why: providerAddWhy}); err != nil {
				t.Fatal(err)
			}
			if err := r.policy.Set(blocked, action, resource, false); err != nil {
				t.Fatal(err)
			}
			if got := r.policy.Decide(allowed, action, resource); got.Outcome != rwire.DecisionOutcomePermitted {
				t.Fatalf("the Allow before the update: %+v", got)
			}
			endRuntime := func() {
				c.p.hostBindings = nil
				r.policy.CurrentHostBinding = nil
			}
			if !tc.running {
				// The runtime ends: no host reconcile sees the update.
				endRuntime()
			}
			key := identity.NormalizeSubjectProgram(c.program)
			for i := range updates {
				row, ok := programRegistrationNow(c.run.d, key)
				if !ok || len(row.Spec.Providers) != 1 {
					t.Fatalf("no registration at the package's program: %+v", row)
				}
				facet := row.Spec.Providers[0]
				facet.Arguments = append(facet.Arguments, "--update", string(rune('a'+i)))
				spec := registration.RegistrationSpec{Program: "llamacpp-provider.exe", Providers: []registration.ProviderFacet{facet}}
				encoded, err := registrationEncoded(registration.EncodeRegistrationSpec, &spec)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(filepath.Dir(c.program), packageDeclarationFile), encoded, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := c.p.discoverProviderRegistrations(ctx, c.run.d, false); err != nil {
					t.Fatal(err)
				}
				if after, _ := programRegistrationNow(c.run.d, key); after.Epoch == row.Epoch {
					t.Fatalf("update %d did not change the registration", i+1)
				}
				if tc.running {
					if err := c.p.reconcileHostBindings(ctx, false); err != nil {
						t.Fatal(err)
					}
				}
			}
			// The earlier runtime is stopped and the next runtime starts.
			endRuntime()
			bindFixtureHostRights(t, c.p, r)
			after, known := c.p.hostBindings.currentHostBinding(modelHostName)
			if !known || after == "" || after == before {
				t.Fatalf("binding after the update %q, known %t", after, known)
			}
			if got := r.policy.Decide(allowed, action, resource); got.Outcome != rwire.DecisionOutcomePermitted {
				t.Fatalf("the Allow after the update: %+v", got)
			}
			if got := r.policy.Decide(blocked, action, resource); got.Outcome != rwire.DecisionOutcomeDenied {
				t.Fatalf("the Block after the update: %+v", got)
			}
			if !c.run.d.lock(ctx) {
				t.Fatal("registry lock")
			}
			left := len(c.run.d.v3.programHostBindingsReplaced)
			c.run.d.releaseDirectoryLock()
			if left != 0 {
				t.Fatalf("carried bindings stay recorded: %d programs", left)
			}
			// A second start: the Allow is still there.
			endRuntime()
			bindFixtureHostRights(t, c.p, r)
			if got := r.policy.Decide(allowed, action, resource); got.Outcome != rwire.DecisionOutcomePermitted {
				t.Fatalf("the Allow at the second start: %+v", got)
			}
		})
	}
}

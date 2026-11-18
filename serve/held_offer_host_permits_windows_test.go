//go:build windows

package main

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
)

// blockedApp writes a Block on the model host for a second app, as the
// person's Never answer does; a Block holds for every binding of the host.
func (k *keptModelHost) blockedApp(t *testing.T) rwire.Subject {
	t.Helper()
	r := k.registry.operator.credentials.runtimeRights
	app := rwire.Subject{Account: r.owner, Program: filepath.Join(t.TempDir(), "Blocked.exe")}
	rule := rwire.PolicyRule{Subject: app, Action: inference.ActionComplete, Resource: "host:modelhost", Permit: false}
	if wrote, err := r.policy.EnsureRules(t.Context(), []rwire.PolicyRule{rule}, rights.RuleEdit{By: rwire.Subject{Account: r.owner, Program: k.program}, Why: "answered never"}, t.Context().Err); err != nil || len(wrote) != 1 || !wrote[0] {
		t.Fatalf("block: %v %v", wrote, err)
	}
	return app
}

// decisionAt is app's chat decision on the model host's binding.
func (k *keptModelHost) decisionAt(t *testing.T, app rwire.Subject, binding string) rwire.DecisionOutcome {
	t.Helper()
	ctx := enforce.WithExpectedHostBinding(t.Context(), "modelhost", binding)
	return k.registry.operator.credentials.runtimeRights.decide(ctx, app, inference.ActionComplete, "host:modelhost").Outcome
}

// published publishes the host view after an edit and answers the serving
// binding, which must differ from before.
func (k *keptModelHost) published(t *testing.T, before string) string {
	t.Helper()
	if err := k.registry.providers.reconcileHostBindings(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	after := k.servingBinding(t)
	if after == "" || after == before {
		t.Fatalf("the edit left the binding %q (before %q)", after, before)
	}
	return after
}

// The runtime's held-offer pass gives the package a new hosted model, and so
// a new host binding. The app's Allow and the other app's Block follow it.
func TestAHeldOfferPassKeepsTheHostsPermits(t *testing.T) {
	h := newHeldPair(t)
	allowed := h.k.grantedApp(t)
	blocked := h.k.blockedApp(t)
	before := h.k.servingBinding(t)
	if !h.hosted(h.pass(t)) {
		t.Fatal("the pass hosted nothing")
	}
	after := h.k.published(t, before)
	if !h.k.appBoundTo(t, allowed, after) {
		t.Error("the app's Allow does not decide for the binding the pass made")
	}
	if got := h.k.decisionAt(t, blocked, after); got != rwire.DecisionOutcomeDenied {
		t.Errorf("the Block decides %v after the pass", got)
	}
}

// passEdit is a pass's edit of key with carry: one more hosted model, and
// change applied to the registry state beside it.
func passEdit(t *testing.T, k *keptModelHost, key string, carry []string, change func(*applicationV3Registrations)) {
	t.Helper()
	out := k.run.d.editProgramRegistrationWithEffects(t.Context(), nil, programRegistrationEffects{hostCarryKeys: carry}, func(s *applicationV3Registrations, entries map[string]applicationV3Registration) (registration.Change, error) {
		record, _ := s.programRecord(key)
		spec, err := s.programSpec(t.Context(), key, entries)
		if err != nil {
			return registration.Change{}, err
		}
		edited, err := cloneRegistrationSpec(spec)
		if err != nil {
			return registration.Change{}, err
		}
		edited.Providers[0] = withAnotherModel(edited.Providers[0])
		revision, err := applicationToken()
		if err != nil {
			return registration.Change{}, err
		}
		s.programs, s.legacyPrograms = maps.Clone(s.programs), maps.Clone(s.legacyPrograms)
		if approval, ok := s.programApprovals[key]; ok && approval.Revision == record.Revision {
			s.programApprovals = maps.Clone(s.programApprovals)
			approval.Revision = revision
			s.programApprovals[key] = approval
		}
		record.Revision = revision
		s.keepProgramShape(key, record, *edited)
		s.programSources, s.programDeclarers = maps.Clone(s.programSources), maps.Clone(s.programDeclarers)
		change(s)
		return registration.Change{Outcome: registration.OutcomeApplied}, nil
	})
	if out.Outcome != registration.OutcomeApplied {
		t.Fatalf("the edit: %+v", out)
	}
}

// signedSource records key's image as a signed one, which carries no
// digest.
func signedSource(key string) func(*applicationV3Registrations) {
	return func(s *applicationV3Registrations) {
		source := s.programSources[key]
		source.Code = identity.Code{Subject: "OpenAbstractions", Issuer: "Test CA", Trusted: true, Status: "valid"}
		source.Proof = identity.ProofBound
		source.ImageSHA256 = ""
		s.programSources[key] = source
	}
}

// A pass's edit that also changes the program's recorded image, its
// publisher, its file or its declarer keeps no permit: the person is asked.
// A pass's edit of a signed program that changes only its models keeps the
// Allow.
func TestAPassEditThatChangesTheProgramKeepsNoAllow(t *testing.T) {
	cases := []struct {
		name   string
		signed bool
		change func(key string, s *applicationV3Registrations)
		keeps  bool
	}{
		{name: "image", change: func(key string, s *applicationV3Registrations) {
			source := s.programSources[key]
			source.ImageSHA256 = strings.Repeat("0", 64)
			s.programSources[key] = source
		}},
		{name: "declarer", change: func(key string, s *applicationV3Registrations) {
			s.programDeclarers[key] = `C:\Other\Other.exe`
		}},
		{name: "signed publisher", signed: true, change: func(key string, s *applicationV3Registrations) {
			source := s.programSources[key]
			source.Code.Subject = "Another Publisher"
			s.programSources[key] = source
		}},
		{name: "signed file", signed: true, change: func(key string, s *applicationV3Registrations) {
			source := s.programSources[key]
			source.FileKey += "-replaced"
			s.programSources[key] = source
		}},
		{name: "signed models only", signed: true, change: func(string, *applicationV3Registrations) {}, keeps: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			k, key, _ := takenOverPackage(t)
			if c.signed {
				passEdit(t, k, key, nil, signedSource(key))
			}
			app := k.grantedApp(t)
			before := k.servingBinding(t)
			passEdit(t, k, key, []string{key}, func(s *applicationV3Registrations) { c.change(key, s) })
			after := k.published(t, before)
			if kept := k.decisionAt(t, app, after) == rwire.DecisionOutcomePermitted; kept != c.keeps {
				t.Errorf("after the edit the app's Allow is kept: %v, want %v", kept, c.keeps)
			}
		})
	}
}

// The package reconcile pass hosts the models the stores hold; the app's
// Allow follows the binding it makes.
func TestAPackageReconcileKeepsTheAppsAllow(t *testing.T) {
	k, key, composed := takenOverPackage(t)
	app := k.grantedApp(t)
	before := k.servingBinding(t)
	if _, err := k.registry.providers.reconcileModelHost(t.Context(), composed, func(string, string) bool { return false }); err != nil {
		t.Fatal(err)
	}
	row, _ := programRegistrationNow(k.run.d, key)
	if !slices.Contains(names(registrationHosted(row.Spec)), "m=store/object") {
		t.Fatalf("the reconcile hosted %v", names(registrationHosted(row.Spec)))
	}
	after := k.published(t, before)
	if !k.appBoundTo(t, app, after) {
		t.Error("the app's Allow does not decide for the binding the reconcile made")
	}
}

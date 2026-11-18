package main

import (
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// An engine that states its models itself declares none. The runtime routes
// to it, publishes its binding with the other hosts, and saves an Allow for it.
func TestLiveModelProviderHasAHostBinding(t *testing.T) {
	f := newRealWithdrawFixture(t)
	open := make(chan struct{})
	close(open)
	f.gateMu.Lock()
	f.gate = open
	f.gateMu.Unlock()
	const name = "live-image"
	// `provider add` stores the long path; a test binary can run under a short one.
	program := identity.CanonicalProgramPath(registrableSelf(t))
	file := providerFile{Version: 2, Generation: "live-1", DeclaredBy: declaredByOperator, DeclaredAt: 1,
		Declaration: providerDeclaration{Name: name, Program: program, Endpoint: "private-live-image", Transport: transportNative,
			Contracts: []string{inference.ImageContract, modelsContract}, Resources: []string{"profile:image"}, Activation: wire.ActivationOnDemand.String()}}
	f.p.endpointFor = func(name string) (string, error) { return fixtureProviderEndpoint(t, name) }
	f.p.mu.Lock()
	_, revision, err := f.p.read()
	f.p.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if added := f.p.add(revision, file); added.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("add %s: %+v", name, added)
	}
	f.p.mu.Lock()
	supervisor := f.p.supervisors[name]
	f.p.mu.Unlock()
	if supervisor == nil {
		t.Fatalf("%s has no supervisor", name)
	}
	t.Cleanup(func() { _ = supervisor.halt() })
	supervisor.recheckSavedProvider(f.ctx)
	if why := supervisor.imageBlockReason(); why != "" {
		t.Fatalf("%s is not offered: %s", name, why)
	}
	if err := f.o.refreshHostsContext(f.ctx, false); err != nil {
		t.Fatal(err)
	}
	routed := ""
	for _, host := range f.routes.Hosts() {
		if host.Name == name {
			routed = host.BindingID
		}
	}
	if routed == "" {
		t.Fatalf("the router lists no %s: %+v", name, f.routes.Hosts())
	}
	current := f.p.hostBindings.current.Load()
	if current.view == nil || current.held || f.p.hostBindings.retrying.Load() {
		t.Fatalf("the host view was not published: %+v retrying=%t", current, f.p.hostBindings.retrying.Load())
	}
	for _, host := range []string{name, f.hostName} {
		if binding, known := f.p.hostBindings.currentHostBinding(host); !known || binding == "" {
			t.Fatalf("%s has binding %q, known %t", host, binding, known)
		}
	}
	rule := rwire.PolicyRule{Subject: f.subjectRule, Action: inference.ActionComplete, Resource: inference.ResourceHost(name), Permit: true}
	if saved, err := f.r.policy.EnsureRules(f.ctx, []rwire.PolicyRule{rule}, rights.RuleEdit{By: f.r.self(), Why: hostAddWhy}, f.ctx.Err); err != nil || len(saved) != 1 || !saved[0] {
		t.Fatalf("an Allow for %s was not saved: %v %v", name, saved, err)
	}
}

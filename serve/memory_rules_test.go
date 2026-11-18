package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	inference "github.com/openabstractions/abstraction-inference/go"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// lenderDeclaration is a native provider named name serving loan@1, as
// residency's.
func lenderDeclaration(name, program string) wire.Declaration {
	return wire.Declaration{Name: name, Program: program, Arguments: []string{}, Endpoint: "lender",
		Transport: wire.DeclarationTransportNative, Contracts: []string{storageLoan}, Resources: []string{}, Models: []string{},
		Activation: wire.ActivationOnDemand}
}

// RIGHTS-O17, KIT-MR15: a loan@1 lender's hold on memory is one of the exact
// rules its declaration writes, so the typed request the person answers for
// a declaration names it, and Declare writes it with the declaration instead
// of leaving it to the runtime's sweep alone.
func TestALendersMemoryHoldIsARuleOfItsDeclaration(t *testing.T) {
	r, p, o := cardRulesFixture(t)
	program := filepath.Join(t.TempDir(), "residencyd.exe")
	caller := inference.Subject{Account: r.owner, Program: r.operators[0]}
	// Another declaration serving loan@1 holds nothing: the hold is model
	// residency's alone (architect ruling R1 of 2026-11-24).
	for _, other := range []wire.Declaration{lenderDeclaration("lender", program), lenderDeclaration(residencyName, filepath.Join(t.TempDir(), "lender.exe"))} {
		for _, rule := range o.providerRuleList(caller, declarationOf(other)) {
			if rule.action == resourceservice.ActionHold && rule.resource == resourceMemory {
				t.Fatalf("declaration %s of %s lists a hold on memory", other.Name, other.Program)
			}
		}
	}
	listed := false
	for _, rule := range o.providerRuleList(caller, declarationOf(lenderDeclaration(residencyName, program))) {
		if rule.program == filepath.Clean(program) && rule.action == resourceservice.ActionHold && rule.resource == resourceMemory {
			listed = true
		}
	}
	if !listed {
		t.Fatal("the lender's declaration lists no hold on memory among its rules")
	}
	registry := &runtimeRegistry{providers: p, operator: o}
	_, revision, err := p.read()
	if err != nil {
		t.Fatal(err)
	}
	if change := registry.Declare(context.Background(), caller, revision, lenderDeclaration(residencyName, program)); change.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("declare %+v", change)
	}
	read := r.policy.ReadRule(rwire.Subject{Account: r.owner, Program: filepath.Clean(program)}, resourceservice.ActionHold, resourceMemory)
	if read.Outcome != rwire.RuleReadOutcomeFound || !read.Record.Rule.Permit || read.Record.Why != providerAddWhy {
		t.Fatalf("Declare wrote no hold on memory for the lender: %+v", read)
	}
}

// KIT-MR14, KIT-MR15 (architect ruling R1 of 2026-11-24): the runtime's
// sweep writes abstraction.resource/hold and abstraction.resource/lend on
// memory and on the card residency's declaration names, for residencyd's
// program alone, with why "provider add". Another loan@1 declaration gets
// neither.
func TestTheSweepWritesResidencysHoldAndLendOnMemoryAndItsCard(t *testing.T) {
	r, p, o := cardRulesFixture(t)
	if err := r.install([]string{resourceservice.LendAction}, nil); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(t.TempDir(), "residencyd.exe")
	other := filepath.Join(t.TempDir(), "lender.exe")
	residency := lenderDeclaration(residencyName, program)
	residency.Resources = []string{"card:1"}
	another := lenderDeclaration("lender", other)
	another.Endpoint = "another-lender"
	for _, d := range []wire.Declaration{residency, another} {
		_, revision, err := p.read()
		if err != nil {
			t.Fatal(err)
		}
		if change := p.add(revision, providerFile{Version: providerFileVersion, Declaration: declarationOf(d), DeclaredBy: r.operators[0], DeclaredAt: time.Now().UnixMilli()}); change.Outcome != wire.DeclarationEditOutcomeApplied {
			t.Fatalf("add %s: %+v", d.Name, change)
		}
	}
	// The declaration's rule list names hold on its card once.
	caller := inference.Subject{Account: r.owner, Program: r.operators[0]}
	cardHolds := 0
	for _, rule := range o.providerRuleList(caller, declarationOf(residency)) {
		if rule.action == resourceservice.ActionHold && rule.resource == "card:1" {
			cardHolds++
		}
	}
	if cardHolds != 1 {
		t.Fatalf("residency's rule list names hold on its card %d times", cardHolds)
	}
	writeMemoryHoldRules(o, p)()
	for _, action := range []string{resourceservice.ActionHold, resourceservice.LendAction} {
		for _, resource := range []string{resourceMemory, "card:1"} {
			read := r.policy.ReadRule(rwire.Subject{Account: r.owner, Program: filepath.Clean(program)}, action, resource)
			if read.Outcome != rwire.RuleReadOutcomeFound || !read.Record.Rule.Permit || read.Record.Why != providerAddWhy {
				t.Fatalf("the sweep wrote no %s on %s for residencyd: %+v", action, resource, read)
			}
			if read := r.policy.ReadRule(rwire.Subject{Account: r.owner, Program: filepath.Clean(other)}, action, resource); read.Outcome != rwire.RuleReadOutcomeUnknown {
				t.Fatalf("another lender holds %s on %s: %+v", action, resource, read)
			}
		}
	}
}

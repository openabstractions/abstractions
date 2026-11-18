package main

import (
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestExactCommandAllowDecidesDestroyAndClassBlockWins(t *testing.T) {
	f, _ := starterFixture(t, false, true)
	command := &f.manifest.Offers.Commands[len(f.manifest.Offers.Commands)-1]
	command.Class = appmodel.CommandClassDestroy
	f.description.Commands[len(f.description.Commands)-1].Class = command.Class
	const app, action = "fixture", "abstraction.facade/command.destroy"
	p := f.g.policy.policy
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	p.Definitions = catalog
	selection, err := grants.AppCommandSelection(action, grants.AppCommandTarget{App: app, Command: command.Name})
	if err != nil {
		t.Fatal(err)
	}
	rev, err := p.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	edit, err := p.SetSelectorRuleContext(t.Context(), rev.Revision,
		rwire.SelectorRule{Subject: f.subject, Selection: selection, Permit: true},
		rights.RuleEdit{By: f.subject}, func() error { return nil })
	if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("exact Allow: %+v %v", edit, err)
	}
	if outcome, reason := f.end(t, 181); outcome != appmodel.CommandOutcomeApplied || f.effects.Load() != 1 {
		t.Fatalf("exact Allow did not decide the call: %s %s, deliveries %d", outcome, reason, f.effects.Load())
	}
	if err := p.Set(f.subject, action, "app:"+app, false); err != nil {
		t.Fatal(err)
	}
	if outcome, reason := f.end(t, 182); outcome != appmodel.CommandOutcomeNotPermitted || f.effects.Load() != 1 {
		t.Fatalf("class Block did not override the exact Allow: %s %s, deliveries %d", outcome, reason, f.effects.Load())
	}
}

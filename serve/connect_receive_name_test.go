package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/grants"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A Connect writes an integration's rules for its registered program and its
// declared agent host. The receiver name is exclusive: written for both, the
// Connect's one rights change is refused whole. Connect writes the name for
// the registered program alone, and the host keeps its other rules.
func TestConnectWritesTheReceiverNameForTheRegisteredProgramOnly(t *testing.T) {
	f := newSelfRegisteredRunWith(t, false).f
	policy := f.a.rights.policy
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	policy.Definitions = catalog
	for _, action := range []string{grants.ApplicationReceiveAction, ActionApplicationMessage} {
		if err := policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	programs := []appConnectProgram{
		{src: applicationV3Source{Program: f.comfy.Program}, pin: rights.ConnectProgram{Path: f.comfy.Program}},
		{src: applicationV3Source{Program: f.lemonade.Program}, pin: rights.ConnectProgram{Path: f.lemonade.Program}, host: true},
	}
	requests := []struct{ action, resource string }{
		{grants.ApplicationReceiveAction, "app:notes"},
		{ActionApplicationMessage, "app:drafts"},
	}
	build := func(filter bool) ([]rwire.PolicyRule, []rights.ConnectProgram) {
		var rules []rwire.PolicyRule
		var pins []rights.ConnectProgram
		for _, r := range requests {
			for _, p := range programs {
				if filter && !connectRuleFor(r.action, p) {
					continue
				}
				rules = append(rules, rwire.PolicyRule{Subject: rwire.Subject{Account: f.comfy.Account, Program: p.src.Program}, Action: r.action, Resource: r.resource, Permit: true})
				pins = append(pins, p.pin)
			}
		}
		return rules, pins
	}
	hold := func(apply func() error) error { return apply() }
	allow := func() error { return nil }
	rules, pins := build(false)
	if _, err := policy.WriteConnectRules(t.Context(), "notes", strings.Repeat("a", 48), rules, pins, f.a.rights.self(), false, allow, hold); !errors.Is(err, rights.ErrExclusiveHeld) {
		t.Fatalf("two holders of one name were written: %v", err)
	}
	rules, pins = build(true)
	if _, err := policy.WriteConnectRules(t.Context(), "notes", strings.Repeat("b", 48), rules, pins, f.a.rights.self(), false, allow, hold); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if holder, held, err := policy.ExclusiveHolder(t.Context(), f.comfy.Account, grants.ApplicationReceiveAction, "app:notes"); err != nil || !held || holder.Program != f.comfy.Program {
		t.Fatalf("the name's holder: %v %v %v", holder, held, err)
	}
	if got := policy.ReadRule(rwire.Subject{Account: f.comfy.Account, Program: f.lemonade.Program}, ActionApplicationMessage, "app:drafts"); got.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("the host lost its other rule: %v", got.Outcome)
	}
}

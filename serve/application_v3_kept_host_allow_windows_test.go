package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A kept-application Allow names the connector's host as its subject and
// holds only for calls through that host's enrolled connector. The host
// program calling the gateway directly gets no standing Allow from it, and
// the edit command is not delivered.
func TestKeptHostAllowDoesNotDecideDirectHostCall(t *testing.T) {
	f, _ := starterFixture(t, false, true)
	permission := &answererFixture{a: f.g.asks}
	command := &f.manifest.Offers.Commands[len(f.manifest.Offers.Commands)-1]
	command.Class = appmodel.CommandClassEdit
	f.description.Commands[len(f.description.Commands)-1].Class = command.Class
	p := f.g.policy.policy
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	p.Definitions = catalog
	kept, err := grants.KeptApplicationClassSelection(grants.KeptApplicationClassTarget{Application: "fixture",
		Keep: strings.Repeat("a", 48), Command: command.Name, Class: "edit", Enrollment: strings.Repeat("b", 48)})
	if err != nil {
		t.Fatal(err)
	}
	rev, err := p.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	edit, err := p.SetSelectorRuleContext(t.Context(), rev.Revision, rwire.SelectorRule{Subject: f.subject, Selection: kept, Permit: true},
		rights.RuleEdit{By: f.subject}, func() error { return nil })
	if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("kept Allow: %+v %v", edit, err)
	}
	if got := f.g.commandRule(t.Context(), applicationV3Caller{subject: f.subject}, &applicationV3Kept{manifest: f.manifest}, appmodel.CommandClassEdit, command.Name); got == rwire.DecisionOutcomePermitted {
		t.Fatal("a kept Allow decided the exact command rule")
	}
	done := make(chan error, 1)
	go func() {
		_, err := f.c.Call(receiptKey(184, time.Now()), appmodel.GatewayCall{Application: "fixture", Instance: f.instance, Tool: command.Name, Arguments: `{}`, ExpectedRevision: "r1"})
		done <- err
	}()
	wait := openTestWait(t)
	limit, poll := time.After(wait), wait/1000
	for finished := false; !finished; {
		select {
		case <-done:
			finished = true
		case <-limit:
			t.Fatal("the direct call neither finished nor asked")
		case <-time.After(poll):
			// The direct call asks the person; the test declines.
			for _, q := range pendingApplicationQuestions(t, permission) {
				if slices.Contains(q.Options, "refuse") {
					answer(t, permission, q.ID, "refuse")
				}
			}
		}
	}
	if f.effects.Load() != 0 {
		t.Fatalf("the host's direct call was delivered: %d", f.effects.Load())
	}
}

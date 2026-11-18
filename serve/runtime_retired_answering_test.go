package main

import (
	"errors"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A connector bound to an enrolled launcher is refused on every ask other
// than an action approval: the enrollment request, the answerer gate, a
// routine question's listing and answer, a shared choice and the party
// check. The question stays pending and the policy unchanged.
func TestRuntimeRefusesConnectorAnswerOnEveryOtherAsk(t *testing.T) {
	f, connector, claude := connectorFixture(t)
	who := bound(t, f, connector, claude)
	if edit := f.enroll(t, claude.subject); edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("enroll %v", edit.Outcome)
	}
	lookup := f.ask(t, f.comfy, host.ModelLookupAction, "hf")
	before := f.revision(t)
	if got := f.a.askForAnswering(t.Context(), who); got.Outcome != rwire.DecisionOutcomeForbidden {
		t.Fatal("enrollment request", got.Outcome)
	}
	if _, _, err := f.a.answererGate(t.Context(), who); !errors.Is(err, asks.ErrAnswererForbidden) {
		t.Fatal("answerer gate", err)
	}
	if f.answerable(who, lookup, "allow") {
		t.Fatal("routine question listed to the connector")
	}
	if outcome, _ := f.answer(who, lookup.ID, "allow"); outcome != "forbidden" {
		t.Fatal("routine answer", outcome)
	}
	if _, err := f.a.authorizeChoiceAnswerer(t.Context(), nil, asks.ChoiceCandidate{}); err == nil {
		t.Fatal("shared choice answered")
	}
	if err := f.a.checkAnswerParties(t.Context(), who, asks.FirstUseParties(lookup, f.comfy.Program)); !errors.Is(err, asks.ErrAnswererForbidden) {
		t.Fatal("party check", err)
	}
	record, found, err := f.a.book.ApplicationRecord(lookup.ID)
	if err != nil || !found || !record.Pending() || f.revision(t) != before {
		t.Fatal("the connector changed the question or policy", record, err)
	}
}

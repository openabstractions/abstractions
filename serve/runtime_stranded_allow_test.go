package main

import (
	"testing"

	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The owner's Book after preview 0.9.0-preview.20261206.5: OpenCode's
// first-use Allow on the model host was answered and never saved, so every
// later request read not_granted with no question waiting. The next start
// releases it and the app is asked again; a saved Allow stays answered.
func TestStartReleasesAnAnsweredAllowThatWasNeverSaved(t *testing.T) {
	// A first-use grant without host provenance keeps the fixture to the
	// Book and Rights; the repair reads neither the host nor its binding.
	const action, resource = "abstraction.model/lookup", "hf"
	f := newOperatorAllowFixture(t, []string{action})
	stranded := f.question(t, action, resource)
	if _, outcome, err := f.a.book.AnswerApplication(stranded.ID, "allow"); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	if again := f.a.admit(f.target, nil, action, resource); again != "" {
		t.Fatalf("the stranded Allow already asks again: %q", again)
	}
	f.reload(t, []string{action})
	if err := f.a.withdrawStale(); err != nil {
		t.Fatal(err)
	}
	if _, found, err := f.a.book.ApplicationRecord(stranded.ID); err != nil || found {
		t.Fatalf("the unsaved Allow survived the start: %t %v", found, err)
	}
	again := f.question(t, action, resource)
	if again.ID == stranded.ID || !again.Pending() {
		t.Fatalf("no fresh question after the start: %+v", again)
	}
	// An Allow whose permit was saved stays answered across a start.
	if _, outcome, err := f.a.book.AnswerApplication(again.ID, "allow"); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	if got, err := f.a.applyOperatorAllow(t.Context(), f.panel, f.revision(t), again.ID, func() error { return nil }); err != nil || got.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("save: %+v %v", got, err)
	}
	f.reload(t, []string{action})
	if err := f.a.withdrawStale(); err != nil {
		t.Fatal(err)
	}
	if saved, found, err := f.a.book.ApplicationRecord(again.ID); err != nil || !found || saved.Option != "allow" {
		t.Fatalf("the saved Allow was released: %t %v", found, err)
	}
}

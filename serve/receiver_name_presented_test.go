package main

import (
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// A fresh name's question reaches the presenter: the Book offers it to a
// presentation claim, which logs asks.popup.shown.
func TestFreshNameQuestionIsOfferedToThePresenter(t *testing.T) {
	run, _ := receiverPathRun(t)
	ctx, d, f := run.ctx, run.d, run.f
	notes := wire.ApplicationDescriptor{Name: "notes", Program: f.comfy.Program, Title: "Notes", StartGuidance: "Open"}
	if r := d.register(ctx, f.comfy, notes); r.Reason != receiveNamePending {
		t.Fatalf("register: %+v", r)
	}
	asked := receiveQuestions(run, f.comfy.Program, "notes")
	if len(asked) != 1 {
		t.Fatalf("asked %d", len(asked))
	}
	claim, err := f.a.book.ClaimPresentation(asks.PresentationSession{Account: f.comfy.Account, Session: "session"})
	if err != nil || claim.ID != asked[0] {
		t.Fatalf("the presenter was offered %q (%v), want the name question %q", claim.ID, err, asked[0])
	}
}

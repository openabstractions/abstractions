package main

import (
	"context"
	"testing"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
)

// RULING-2026-11-28-asks-answering-over-mcp, item 2: the enrollment
// question names the app that will answer.
func TestEnrollmentQuestionNamesTheApp(t *testing.T) {
	claude := nativePresenterProgram("claude", "claude.exe")
	record := firstUseFixture("question-enroll", claude, "abstraction.asks/question.answer", "apps")
	surface := &fakeSurface{option: "allow"}
	p := testPresenter(unlockedSession(), surface, &fakeOperator{records: []askclient.RecordMetadata{record}}, &fakeRules{})
	if result := p.present(context.Background(), record); result.Outcome != presentAnswered {
		t.Fatalf("present %+v", result)
	}
	if len(surface.shown) != 1 || surface.shown[0].Instruction != "Let claude answer everyday questions for you?" {
		t.Fatalf("shown %+v", surface.shown)
	}
}

package main

import (
	"context"
	"strings"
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

// The pair question names both apps and says in one line what the asking
// app asks about.
func TestActionApprovalQuestionNamesBothApps(t *testing.T) {
	claude := nativePresenterProgram("claude", "claude.exe")
	record := firstUseFixture("question-pair", claude, "abstraction.asks/question.answer", "app:opencode")
	surface := &fakeSurface{option: "allow"}
	p := testPresenter(unlockedSession(), surface, &fakeOperator{records: []askclient.RecordMetadata{record}}, &fakeRules{})
	if result := p.present(context.Background(), record); result.Outcome != presentAnswered {
		t.Fatalf("present %+v", result)
	}
	if len(surface.shown) != 1 {
		t.Fatalf("shown %+v", surface.shown)
	}
	view := surface.shown[0]
	t.Logf("popup: %q | content %q | details %q", view.Instruction, view.Content, view.Details)
	if view.Instruction != "Let claude answer opencode's questions?" || !strings.HasPrefix(view.Content, "When opencode needs permission, for example to run a command or open a folder outside its project, claude can answer for you. Activity shows every answer.\n") {
		t.Fatalf("pair words: %q / %q", view.Instruction, view.Content)
	}
}

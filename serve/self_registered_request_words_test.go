package main

import (
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// The question made when an app's request list cannot be read lists every
// request in the words of the normal question, a request with no first-use
// words included, and leaves out a request that has no words at all.
func TestTheFallbackQuestionShowsNoCodeName(t *testing.T) {
	requests := []registration.RequestedPermission{
		{Action: "abstraction.asks/question.ask", Resource: `"account"`, Purpose: "Asks before it acts"},
		{Action: "example.unknown/act", Resource: `"account"`},
	}
	lines, purposes := selfRegisteredRequestWords("editor", requests, "Editor", func(string) string { return "" })
	want, ok := questionRequestWords("abstraction.asks/question.ask", "account", func(string) string { return "" })
	if !ok || want == "" {
		t.Fatal("the normal question has no words for question.ask")
	}
	if lines != want || purposes != want+": Asks before it acts" {
		t.Fatalf("the fallback question reads %q / %q, the normal one %q", lines, purposes, want)
	}
	if strings.Contains(lines+purposes, "abstraction.") || strings.Contains(lines+purposes, "example.") {
		t.Fatalf("the fallback question shows a code name: %q / %q", lines, purposes)
	}
}

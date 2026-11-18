package main

import (
	"strings"
	"testing"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
)

// An agent's answer words the answered state and reaches only a window
// that is displayed; the person's own answer through the operator door
// words nothing.
func TestAnsweredStateReachesOnlyAShownWindow(t *testing.T) {
	view := trayQuestionPresentation{Instruction: "Allow ComfyUI to use AI models?"}
	responder, operator := askclient.AnswererResponder, askclient.AnswererOperator
	question := func(by *askclient.Answerer) askclient.AttributedQuestion {
		return askclient.AttributedQuestion{Answerer: `C:\Agents\helper.exe`, Question: askclient.OperatorQuestion{AnsweredBy: by,
			Record: &askclient.RecordMetadata{ID: "q1", Option: "allow", Answered: "2026-12-30T01:00:00Z"}}}
	}
	if _, ok := answeredViewFor(t.Context(), question(&operator), view); ok {
		t.Fatal("the person's own answer was worded as an agent's")
	}
	words, ok := answeredViewFor(t.Context(), question(&responder), view)
	if !ok || !strings.HasSuffix(words.Heading, " allowed ComfyUI to use AI models.") || !strings.Contains(words.Details, `Answered by: C:\Agents\helper.exe`) {
		t.Fatalf("answered words %+v %v", words, ok)
	}
	delivery := newAnsweredDelivery()
	if delivery.deliver(words) {
		t.Fatal("a window that never showed received the answered state")
	}
	delivery.MarkShown()
	if !delivery.deliver(words) || (<-delivery.Views()).Heading != words.Heading {
		t.Fatal("a shown window did not receive the answered state")
	}
}

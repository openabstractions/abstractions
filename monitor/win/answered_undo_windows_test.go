//go:build windows && !panel

package win

import "testing"

// A click on Undo that did not come from the person's own input changes
// nothing: Undo never runs and the window stays as it is.
func TestAnsweredUndoCountsOnlyRealInput(t *testing.T) {
	if activeRealInput.Load() != nil {
		t.Skip("a real-input guard is running")
	}
	ran := false
	view := &AnsweredPrompt{Undo: true, UndoCommit: func() <-chan string { ran = true; return nil }}
	if r := answeredUndo(QuestionPrompt{}, view, realInputTarget{label: "Undo"}); r != nil || ran {
		t.Fatalf("a synthetic Undo click ran Undo: %v %v", r, ran)
	}
	if r := answeredUndo(QuestionPrompt{}, &AnsweredPrompt{Undo: true}, realInputTarget{label: "Undo"}); r != nil {
		t.Fatal("an answered state without Undo started one")
	}
}

package main

import (
	"context"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A question for a host declaration is posted only while the call that asked
// still waits. A call that ended first posts no question, and the declaration
// is never applied; a call that waits gets its question.
func TestDeclarationQuestionIsPostedOnlyWhileItsCallWaits(t *testing.T) {
	var changes *rightsChanges
	gatedRuntimeWith(t, func(o *runtimeFlags) {
		o.composedRights = func(r *runtimeRights) {
			r.composedChanges = func(c *rightsChanges) { changes = c }
		}
	})
	if changes == nil {
		t.Fatal("the runtime composed no rights changes")
	}
	program := testProgram(t)
	by := rwire.Subject{Account: changes.r.owner, Program: program}
	pending := func() int {
		t.Helper()
		records, _, err := changes.asks.book.ApplicationHistory()
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, record := range records {
			if record.Pending() && record.Key == asks.RightsChangeKey {
				n++
			}
		}
		return n
	}
	applied := false
	apply := func(context.Context) bool { applied = true; return true }
	ended, end := context.WithCancel(context.Background())
	end()
	gone := rwire.PolicyChange{Kind: rwire.ChangeKindDeclaration, Name: "left-host", Address: "http://127.0.0.1:1"}
	if state := changes.requestDeclaration(ended, by, changes.requesterOf(nil, by), gone, nil, apply); state.ID != "" {
		t.Fatal("a question was posted for a call that had ended", state)
	}
	if n := pending(); n != 0 || applied {
		t.Fatal("the ended call left a question or a declaration", n, applied)
	}
	waits := rwire.PolicyChange{Kind: rwire.ChangeKindDeclaration, Name: "waiting-host", Address: "http://127.0.0.1:2"}
	if state := changes.requestDeclaration(t.Context(), by, changes.requesterOf(nil, by), waits, nil, apply); state.ID == "" {
		t.Fatal("no question for a call that waits", state)
	}
	if n := pending(); n != 1 || applied {
		t.Fatal("the waiting call's question", n, applied)
	}
}

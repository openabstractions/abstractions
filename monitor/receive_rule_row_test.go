package main

import (
	"testing"

	"github.com/openabstractions/abstraction-facade/go/grants"
)

// A name rule reads on an app's page as the app it receives messages as,
// allowed or blocked, and in the popup's heading as the name it uses.
func TestReceiverNameRowNamesTheName(t *testing.T) {
	for _, permit := range []bool{true, false} {
		rows := presentRuleRows(nil, []policyRuleView{{Action: grants.ApplicationReceiveAction, Resource: "app:notes", Permit: permit}})
		if len(rows) != 1 || rows[0].Label != "Receive messages as another app" || rows[0].Permit != permit {
			t.Fatalf("permit %v: %+v", permit, rows)
		}
	}
	if got := firstUseHeadingPhrase(nil, grants.ApplicationReceiveAction, "app:notes"); got != "use the name \u201cnotes\u201d" {
		t.Fatalf("heading %q", got)
	}
}

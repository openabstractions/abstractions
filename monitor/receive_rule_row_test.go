package main

import (
	"testing"

	"github.com/openabstractions/abstraction-facade/go/grants"
)

// An app's name reads on its Rights page and in the popup's heading as the
// name it uses, allowed or blocked.
func TestReceiverNameRowNamesTheName(t *testing.T) {
	for _, permit := range []bool{true, false} {
		rows := presentRuleRows(nil, []policyRuleView{{Action: grants.ApplicationReceiveAction, Resource: "app:notes", Permit: permit}})
		if len(rows) != 1 || rows[0].Label != "Uses the name \u201cnotes\u201d" || rows[0].Permit != permit {
			t.Fatalf("permit %v: %+v", permit, rows)
		}
	}
	if got := firstUseHeadingPhrase(nil, grants.ApplicationReceiveAction, "app:notes"); got != "use the name \u201cnotes\u201d" {
		t.Fatalf("heading %q", got)
	}
}

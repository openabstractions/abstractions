package main

import (
	"strings"
	"testing"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// An app's own title heads a set's question; a right-to-left mark or a line
// separator in it never reaches the person's popup.
func TestSetQuestionTitleDropsBidiMarks(t *testing.T) {
	rule := rightswire.PolicyRule{Subject: rightswire.Subject{Account: "a", Program: `C:\apps\x.exe`}, Action: host.ModelLookupAction, Resource: "hf", Permit: true}
	words, _ := setChangeWords(rightswire.PolicyChange{Kind: changeKindSet, Rules: []rightswire.PolicyRule{rule}}, "Chat \u202eCheck\u2028\u2066x", nil)
	if slot := slotWords(words); strings.ContainsAny(slot, "\u202e\u2028\u2066") {
		t.Fatalf("the change slot keeps bidi or line-separator characters: %q", slot)
	}
}

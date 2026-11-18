package main

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// Requests that overflow the question's slot end in one entry that sends
// the person to the window's Details; nothing is cut without saying so.
func TestSelfRegisteredRequestsOverflowToTheDetails(t *testing.T) {
	if got := selfRegisteredJoin([]string{"use AI models", "list available AI models"}, "Editor"); got != "use AI models; list available AI models" {
		t.Fatalf("short list: %q", got)
	}
	var many []string
	for i := 0; i < 30; i++ {
		many = append(many, "hold graphics card memory for a long while")
	}
	got := selfRegisteredJoin(many, "Editor")
	if utf8.RuneCountInString(got) > selfRegisteredSlotLimit || !strings.HasSuffix(got, "more, listed under Details") {
		t.Fatalf("long list: %q", got)
	}
}

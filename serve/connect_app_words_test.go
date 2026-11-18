package main

import (
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// Activity says what connected an app in the person's words.
func TestConnectionWordsNameWhatConnectedTheApp(t *testing.T) {
	for by, want := range map[applications.ConnectedBy]string{
		applications.ConnectedByTurnOn:      "You turned on Claude Code on the Apps page.",
		applications.ConnectedByYourInstall: "Claude Code was connected because OpenAbstractions for Claude Code is on this computer.",
	} {
		if got := connectionWords(by, "Claude Code"); got != want {
			t.Errorf("%s: %q, want %q", by, got, want)
		}
	}
}

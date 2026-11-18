package gateway

import "testing"

// TestAnAnswerCutByAnEngineUpdateSaysSo reads the sentence a person sees
// for a chat answer that ended because its engine was updated.
func TestAnAnswerCutByAnEngineUpdateSaysSo(t *testing.T) {
	if got := endedSentence("host:replaced", "engine-template"); got != "The engine was updated while it was answering. Ask again." {
		t.Fatalf("host:replaced reads %q", got)
	}
}

package gateway

import (
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// Another agent's text read in a free wake prompt's turn starts the limit
// and binds it to that prompt; once the turn ends, a read starts nothing.
func TestAgentTextReadInAFreeWakeTurnStartsTheLimit(t *testing.T) {
	at := time.Now()
	turn := ReplyOnlyTurn{Now: func() time.Time { return at }}
	note := wire.Message{Header: wire.Header{MessageID: "m1", Kind: wire.KindNote, From: "app:peer-app", FromContext: "chat-a"}}
	turn.FreePrompt("wake-1")
	turn.Read([]wire.Message{note})
	if !turn.Active() || turn.prompt != "wake-1" {
		t.Fatalf("a read in a free wake turn left the turn unlimited (prompt %q)", turn.prompt)
	}
	turn.End("")
	if turn.free != "" {
		t.Fatalf("the ended turn kept its free prompt %q", turn.free)
	}
	turn.Read([]wire.Message{note})
	if turn.Active() {
		t.Fatal("a read after the turn ended started the limit")
	}
}

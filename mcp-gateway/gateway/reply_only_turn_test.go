package gateway

import (
	"fmt"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

func TestReplyOnlyEarlierReadRequiresTheExactSenderChat(t *testing.T) {
	at := time.Now()
	turn := ReplyOnlyTurn{Now: func() time.Time { return at }}
	note := func(id, chat string) wire.Message {
		return wire.Message{Header: wire.Header{
			MessageID: id, Kind: wire.KindNote, From: "app:peer-app", FromContext: chat,
		}}
	}
	turn.Read([]wire.Message{note("earlier", "chat-a")})
	if turn.Active() {
		t.Fatal("a body read without a wake marked a turn")
	}
	turn.Begin([]string{"peer-app"})
	turn.Read([]wire.Message{note("first", "chat-b")})
	if turn.CanReply("earlier") {
		t.Fatal("a different chat from the same sender established the reply route")
	}
	at = at.Add(ReplyOnlyLease)
	turn.Begin([]string{"peer-app"})
	turn.Read([]wire.Message{note("second", "chat-a"), note("third", "chat-b")})
	before := turn.until
	if !turn.CanReply("earlier") {
		t.Fatal("a new read from the exact earlier sender chat did not establish its route")
	}
	for _, to := range []MessagesSendInput{
		{Receiver: "app:peer-app", Context: "chat-a", ReplyTo: "earlier"},
		{To: "app:peer-app", Context: "chat-a", ReplyTo: "earlier"},
	} {
		if !turn.CanSendInThread(noAgentNames{}, to) {
			t.Fatal(to)
		}
		to.Context = "chat-b"
		if turn.CanSendInThread(noAgentNames{}, to) {
			t.Fatal("the earlier reply reached the other chat", to)
		}
	}
	if !turn.until.Equal(before) {
		t.Fatal("checking reply routes renewed the lease")
	}
	for i := 0; i < replyOnlyReadLimit; i++ {
		turn.Read([]wire.Message{note(fmt.Sprintf("later-%d", i), "chat-a")})
	}
	if turn.CanReply("earlier") || !turn.CanReply("later-0") || len(turn.localReads) != replyOnlyReadLimit {
		t.Fatal("the older read was not evicted within the bound")
	}
}

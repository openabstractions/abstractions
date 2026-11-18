//go:build windows

package main

import (
	"context"
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// Messages.FullTools on the real runtime and store: only the native owner of
// the receiving chat asks, and only about a chat that shares a thread with
// it, so an agent cannot raise the person's popup for an arbitrary sender.
func TestMessagesFullToolsAsksOnlyForTheOwnersThread(t *testing.T) {
	f := messagesObserveFixture(t)
	a, _ := firstUseBook(t)
	ctx, cancel := context.WithCancel(context.Background())
	full := newMessageFullTools(ctx, a, func() string { return probeSelf().Program })
	t.Cleanup(func() { cancel(); full.workers.Wait() })
	f.other.host.messageFullTools = full
	f.reader.host.messageFullTools = full
	si, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	ri, receiver := messagesStateOpen(t, f, f.other, "other-agent", "target")
	ask := msg.FullToolsRequest{Sender: "app:native-agent", SenderContext: "source", Ask: true}

	// No message has passed between the two chats yet: no thread.
	if out, err := receiver.RequestFullTools(ri, "target", ask); err != nil || out.Outcome != msg.FullToolsOutcomeForbidden {
		t.Fatal("a promotion without a thread", out, err)
	}
	if note, err := sender.Send(si, "source", messagesStateRequest(f, "full-tools-note", msg.KindNote)); err != nil || note.Outcome != msg.OutcomeSent {
		t.Fatal(note, err)
	}
	if out, err := receiver.RequestFullTools(ri, "target", ask); err != nil || out.Outcome != msg.FullToolsOutcomePending {
		t.Fatal("the receiving chat's request", out, err)
	}
	// Another chat of the sender shares no thread with the receiver.
	other := ask
	other.SenderContext = "other-chat"
	if out, err := receiver.RequestFullTools(ri, "target", other); err != nil || out.Outcome != msg.FullToolsOutcomeForbidden {
		t.Fatal("a promotion for another thread", out, err)
	}
	// Only the chat's native owner asks.
	if out, err := receiver.RequestFullTools("not-the-owner", "target", ask); err != nil || out.Outcome != msg.FullToolsOutcomeForbidden {
		t.Fatal("a promotion from another instance", out, err)
	}
	for _, bad := range []msg.FullToolsRequest{{Sender: "native-agent", SenderContext: "source"}, {Sender: "app:native-agent", SenderContext: "bad context"}} {
		if out, err := receiver.RequestFullTools(ri, "target", bad); err != nil || out.Outcome != msg.FullToolsOutcomeInvalid {
			t.Fatal("an invalid request", bad, out, err)
		}
	}
	// A read asks nothing: the open question stays the one.
	read := ask
	read.Ask = false
	if out, err := receiver.RequestFullTools(ri, "target", read); err != nil || out.Outcome != msg.FullToolsOutcomePending {
		t.Fatal(out, err)
	}
}

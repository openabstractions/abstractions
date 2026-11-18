//go:build windows

package main

import (
	"fmt"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// TestSenderSeesReceiverBusy: the receiving chat states busy and a send to
// it answers receiver_activity busy; the chat states idle and the next send
// answers idle.
func TestSenderSeesReceiverBusy(t *testing.T) {
	f := messagesObserveFixture(t)
	source := fmt.Sprintf("source-%d", time.Now().UnixNano())
	instance, chat := messagesTypedChatAt(t, f, f.reader, "native-agent", "busy-chat", "Busy chat", source)
	senderInstance, _ := messagesStateOpen(t, f, f.other, "other-agent", "sender")
	send := func(key string) msg.SendResult {
		t.Helper()
		request := msg.SendRequest{To: "app:native-agent", Context: chat, Kind: msg.KindNote, Subject: key, Body: "note " + key, IdempotencyKey: key, ExpiresUnixMs: f.now.Add(time.Hour).UnixMilli()}
		sent, err := f.other.Send(senderInstance, "sender", request)
		if err != nil || sent.Outcome != msg.OutcomeSent {
			t.Fatal(sent, err)
		}
		return sent
	}
	for _, want := range []msg.ChatActivity{msg.ChatActivityBusy, msg.ChatActivityIdle} {
		if got, err := f.reader.TurnActivity(instance, chat, want); err != nil || got.Outcome != msg.OutcomePage {
			t.Fatal(got, err)
		}
		sent := send(fmt.Sprintf("activity-%v", want))
		if sent.ReceiverActivity == nil || *sent.ReceiverActivity != want {
			t.Fatalf("receiver_activity = %v, want %v", sent.ReceiverActivity, want)
		}
	}
}

// TestQuestionEndedUnansweredTellsTheAsker: a woken turn ends with no reply
// to the question that woke it, and the asking chat gets one
// ended_unanswered record that offers it a wake.
func TestQuestionEndedUnansweredTellsTheAsker(t *testing.T) {
	w := turnWakeFixture(t)
	f := w.f
	q, wake := w.question(t, "ended-question", nil)
	if wake == "" {
		t.Fatal("question projected no wake")
	}
	if got, err := f.reader.TurnWake(w.instance, w.chat, wake); err != nil || got.Outcome != msg.OutcomePage {
		t.Fatal(got, err)
	}
	if got, err := f.reader.TurnWake(w.instance, w.chat, ""); err != nil || got.Outcome != msg.OutcomePage {
		t.Fatal(got, err)
	}
	page := f.other.headersWait("sender", "", 0)
	found := 0
	for _, h := range page.Headers {
		if h.Event != nil && h.Event.Service == serviceEventMessages && h.Event.Subject == q.ID && h.Event.State == serviceEventStateEndedUnanswered {
			found++
		}
	}
	if found != 1 || page.Wake == "" {
		t.Fatalf("ended_unanswered records %d, wake %q, headers %+v", found, page.Wake, page.Headers)
	}
}

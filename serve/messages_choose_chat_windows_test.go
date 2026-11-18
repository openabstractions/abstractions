//go:build windows

package main

import (
	"sync/atomic"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// Through the runtime Messages service: a send names its chat.

// chooseChatRun opens two live Claude chats, Pictures first and Reports one
// second later, and returns their contexts. Reports' title is longer than 60
// characters.
func chooseChatRun(t *testing.T) (r *routingRun, picturesInstance, pictures, reportsInstance, reports string) {
	t.Helper()
	r = newRoutingRun(t)
	clock := r.f.run.d.now
	var offset atomic.Int64
	setDirectoryClock(r.f.run.d, func() time.Time { return clock().Add(time.Duration(offset.Load())) })
	picturesInstance, pictures = messagesTypedChatAt(t, r.f, r.f.other, routingClaude, "chat-pictures", "Pictures", "pictures-source")
	offset.Add(int64(time.Second))
	reportsInstance, reports = messagesTypedChatAt(t, r.f, r.f.other, routingClaude, "chat-reports", chooseChatLongTitle, "reports-source")
	return
}

const chooseChatLongTitle = "Quarterly report for the northern region, second draft with notes"

// chooseChatMessages reads one Claude chat's inbox.
func chooseChatMessages(t *testing.T, r *routingRun, instance, context string) []msg.Message {
	t.Helper()
	page, err := r.f.other.Wait(instance, context, msg.ViewBody, "", "", 0)
	if err != nil || page.Outcome != msg.OutcomePage {
		t.Fatal("chat inbox", page, err)
	}
	return page.Messages
}

// chooseChatExchange has the Pictures chat ask the sending chat a question,
// so the two have exchanged a message.
func chooseChatExchange(t *testing.T, r *routingRun, picturesInstance, pictures string) {
	t.Helper()
	question := msg.SendRequest{To: "app:native-agent", Context: "source", Kind: msg.KindQuestion, Body: "Which branch holds the fix?", IdempotencyKey: "pictures-question", ExpiresUnixMs: r.f.now.Add(time.Hour).UnixMilli(), AnswerByUnixMs: r.f.now.Add(time.Minute).UnixMilli()}
	asked, err := messagesStateClient(r.f.other).SendChat(picturesInstance, "pictures-source", msg.ChatSendRequest{Request: question, ReturnContext: pictures})
	if err != nil || asked.Outcome != msg.OutcomeSent {
		t.Fatal("chat question", asked, err)
	}
}

// A send names its chat. A program name alone
// stores nothing and lists the chats, the one that exchanged a message with
// the sender first although the other has the later activity; the listing
// carries last_exchanged_unix_ms on that chat only; a send with its context
// lands there.
func TestMessagesChooseChatNameAloneRequiresChat(t *testing.T) {
	r, picturesInstance, pictures, reportsInstance, reports := chooseChatRun(t)
	chooseChatExchange(t, r, picturesInstance, pictures)
	out := r.prepare("")
	if out.Outcome != msg.OutcomeInvalid || out.Reason != "chat_required" || out.SendRequest != nil || len(out.Choices) != 2 {
		t.Fatal("a name alone did not answer chat_required with both chats", out)
	}
	if out.Choices[0].Context != pictures || out.Choices[0].LastExchangedUnixMs == 0 || out.Choices[1].Context != reports || out.Choices[1].LastExchangedUnixMs != 0 {
		t.Fatal("the chat that exchanged with the sender is not first", out.Choices)
	}
	if got := chooseChatMessages(t, r, reportsInstance, reports); len(got) != 0 {
		t.Fatal("a name alone stored a message", got)
	}
	page, err := r.sender.InboxesList(msg.InboxQuery{})
	if err != nil || page.Outcome != msg.OutcomePage {
		t.Fatal("listing", page, err)
	}
	listed := map[string]int64{}
	for _, row := range page.Inboxes {
		if row.Program == "app:"+routingClaude {
			listed[row.Context] = row.LastExchangedUnixMs
		}
	}
	if len(listed) != 2 || listed[pictures] == 0 || listed[reports] != 0 {
		t.Fatal("the listing does not show each chat with its last exchange", page.Inboxes)
	}
	chosen := r.prepare(pictures)
	if chosen.Outcome != msg.OutcomePage || chosen.SendRequest == nil {
		t.Fatal("an explicit context did not reach its chat", chosen)
	}
	sent := r.send(*chosen.SendRequest)
	if sent.Outcome != msg.OutcomeSent || sent.Context != pictures {
		t.Fatal(sent)
	}
	delivered := false
	for _, message := range chooseChatMessages(t, r, picturesInstance, pictures) {
		delivered = delivered || message.Header.MessageID == sent.MessageID
	}
	if !delivered {
		t.Fatal("the named chat did not receive the message")
	}
}

// A program with one known chat also answers chat_required, and a closed chat
// of the same program is still listed as known.
func TestMessagesChooseChatOneChatRequiresChat(t *testing.T) {
	r := newRoutingRun(t)
	_, live := r.open("live-one", "Pictures")
	prepared := r.prepare("")
	if prepared.Outcome != msg.OutcomeInvalid || prepared.Reason != "chat_required" || prepared.SendRequest != nil || len(prepared.Choices) != 1 || prepared.Choices[0].Context != live {
		t.Fatal("one chat did not answer chat_required", prepared)
	}
}

// Ruling test 4: a reply by message_id reaches the asking chat while several
// chats are live.
func TestMessagesChooseChatReplyByMessageIDReachesAskingChat(t *testing.T) {
	r, picturesInstance, pictures, reportsInstance, reports := chooseChatRun(t)
	note := r.prepare(reports)
	if note.SendRequest == nil {
		t.Fatal(note)
	}
	if sent := r.send(*note.SendRequest); sent.Outcome != msg.OutcomeSent {
		t.Fatal(sent)
	}
	*r.f.now = r.f.now.Add(time.Second)
	asker := messagesStateClient(r.f.other)
	question := msg.SendRequest{To: "app:native-agent", Context: "source", Kind: msg.KindQuestion, Body: "Which branch holds the fix?", IdempotencyKey: "pictures-question", ExpiresUnixMs: r.f.now.Add(time.Hour).UnixMilli(), AnswerByUnixMs: r.f.now.Add(time.Minute).UnixMilli()}
	asked, err := asker.SendChat(picturesInstance, "pictures-source", msg.ChatSendRequest{Request: question, ReturnContext: pictures})
	if err != nil || asked.Outcome != msg.OutcomeSent {
		t.Fatal("chat question", asked, err)
	}
	reply, err := r.sender.Reply(r.si, "source", asked.MessageID, "The fix is on main.")
	if err != nil || reply.Outcome != msg.OutcomeSent {
		t.Fatal("reply", reply, err)
	}
	replied := false
	for _, message := range chooseChatMessages(t, r, picturesInstance, pictures) {
		replied = replied || message.Header.Kind == msg.KindReply && message.Body == "The fix is on main."
	}
	if !replied {
		t.Fatal("the reply did not reach the asking chat")
	}
	for _, message := range chooseChatMessages(t, r, reportsInstance, reports) {
		if message.Header.Kind == msg.KindReply {
			t.Fatal("the reply reached another live chat", message)
		}
	}
}

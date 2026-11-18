//go:build windows

package main

import (
	"context"
	"testing"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A paired reply the remote peer accepted is recorded locally even when its
// caller left while the send was in flight: the question's remote reply is
// completed and the forward receipt is kept.
func TestMessagesRemoteReplyFinishesAfterCallerLeaves(t *testing.T) {
	f := pairedMessagesFixture(t)
	instance, contextName := f.sender(t, 0)
	f.permit(t, 0, "app:other-agent")
	request := f.request(0, "question")
	request.Kind = msg.KindQuestion
	request.AnswerByUnixMs = f.nodes[0].now.Add(5 * time.Minute).UnixMilli()
	question, err := f.nodes[0].reader.Send(instance, contextName, request)
	if err != nil || question.Outcome != msg.OutcomeSent || question.Reference == nil {
		t.Fatal(question, err)
	}
	receiver := f.nodes[1].other
	pin, err := receiver.call.RetainProcess()
	if err != nil {
		t.Fatal(err)
	}
	_, subject, session, _, err := nativeInboxPeer(pin, time.Now())
	pin.Close()
	if err != nil {
		t.Fatal(err)
	}
	presence := receiver.host.directory.announceInSession(t.Context(), subject, session, fwire.ApplicationPresence{Application: "other-agent", LeaseMs: 60000, Interfaces: []fwire.ApplicationInterface{}, Contexts: []fwire.ApplicationContext{{Name: "target"}}})
	if presence.Outcome != fwire.ApplicationOutcomeApplied {
		t.Fatal(presence)
	}
	if opened, e := receiver.InboxOpen(presence.Instance, "target", "ready"); e != nil || opened.Outcome != msg.OutcomeOpened {
		t.Fatal(opened, e)
	}
	if err = receiver.host.messageRights.policy.Set(subject, ActionApplicationMessage, messagePeerResource(f.keys[0], "app:native-agent"), true); err != nil {
		t.Fatal(err)
	}
	if err = f.nodes[0].reader.host.messageRights.policy.Set(rights.Subject{Account: f.nodes[0].reader.host.owner, Program: "remote:" + f.keys[1]}, ActionApplicationMessage, "app:native-agent", true); err != nil {
		t.Fatal(err)
	}
	reply := msg.SendRequest{PeerKey: f.keys[0], To: "app:native-agent", Context: contextName, Kind: msg.KindReply, Subject: "reply", Body: "reply body", IdempotencyKey: "remote-reply", ExpiresUnixMs: f.nodes[1].now.Add(time.Hour).UnixMilli(), ReplyReference: question.Reference}

	// The caller leaves once the remote peer has accepted the reply.
	ctx, leave := context.WithCancel(receiver.ctx)
	defer leave()
	caller := &messagesReceiver{host: receiver.host, call: receiver.call, ctx: ctx}
	left := false
	f.nodes[1].store.boundary = func(at string) error {
		if at == "remote_reply_returned" && !left {
			left = true
			leave()
		}
		return nil
	}
	sent, err := caller.Send(presence.Instance, "target", reply)
	f.nodes[1].store.boundary = nil
	if err != nil || !left || sent.Outcome != msg.OutcomeSent || sent.Reference == nil || sent.Reference.OwnerPeerKey != f.keys[0] {
		t.Fatal(sent, err, left)
	}

	store := receiver.host.messages
	stored, key, err := store.readByID(t.Context(), question.MessageID)
	if err != nil || stored == nil {
		t.Fatal(stored, err)
	}
	state, err := store.currentState(t.Context(), key, stored)
	if err != nil || state.RemoteReply == nil || !state.RemoteReply.Completed || state.RemoteReply.Reference == nil || *state.RemoteReply.Reference != *sent.Reference || state.TaskState != msg.TaskStateCompleted {
		t.Fatal("the accepted reply was not finished locally", state, err)
	}
	actor, _, _, ok := receiver.owner(presence.Instance, "target")
	if !ok {
		t.Fatal("native receiver ended")
	}
	receipt, err := store.readRecord(t.Context(), store.forwardKey(actor, reply.PeerKey, reply.IdempotencyKey))
	if err != nil || receipt == nil || receipt.Forward == nil || receipt.Forward.Reference != *sent.Reference {
		t.Fatal("the accepted reply kept no forward receipt", receipt, err)
	}
}

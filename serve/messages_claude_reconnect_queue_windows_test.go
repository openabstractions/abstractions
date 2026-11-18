//go:build windows

package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// The same native account, kept launcher, and chat title can accompany a
// different Claude session ID after reconnect. Exercise the original accepted
// queue through native inbox ownership and a reload of the retained chat store.
func TestMessagesClaudeReconnectWithDifferentSessionKeepsOriginalQueue(t *testing.T) {
	f := messagesObserveFixture(t)
	const oldID, newID = "2091b75e-543b-4fe4-afd9-d739606c63d1", "770a8000-e380-464e-af47-0ac9031a90dd"
	const app, title, source = "native-agent", "Release discussion", "sender"
	oldInstance, oldContext := messagesTypedChatAt(t, f, f.reader, app, oldID, title, "claude-old-source")
	f.run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := f.run.d.attachApplicationV3(f.run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	if err := f.run.d.refreshMessageParties(f.run.ctx); err != nil {
		t.Fatal(err)
	}
	senderInstance, sender := messagesStateOpen(t, f, f.other, "other-agent", source)
	pin, err := f.reader.call.RetainProcess()
	if err != nil {
		t.Fatal(err)
	}
	_, subject, session, _, err := nativeInboxPeer(pin, f.run.d.now())
	pin.Close()
	if err != nil {
		t.Fatal(err)
	}
	if out := f.run.d.withdrawInSession(f.run.ctx, subject, session, app, oldInstance); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal("withdraw old helper", out)
	}

	note := msg.KindNote
	prepared, err := sender.Prepare(senderInstance, source, msg.PrepareRequest{
		Receiver: "app:" + app, Context: oldContext, Kind: &note, Body: "queued before reconnect",
	})
	if err != nil || prepared.Outcome != msg.OutcomePage || prepared.SendRequest == nil || prepared.Reason != "" || prepared.SendRequest.Context != oldContext {
		t.Fatal("prepare to the closed retained chat", prepared, err)
	}
	sent, err := sender.Send(senderInstance, source, *prepared.SendRequest)
	if err != nil || sent.Outcome != msg.OutcomeSent {
		t.Fatal("accept the original message", sent, err)
	}

	store, err := openMessageStore(f.run.state, f.store.now)
	if err != nil {
		t.Fatal(err)
	}
	f.reader.host.messages = store
	call, _ := messages1608Call(t)
	newReader := &messagesReceiver{host: f.reader.host, call: call, ctx: f.reader.ctx}
	newInstance, newContext := messagesTypedChatAt(t, f, newReader, app, newID, title, "claude-new-source")
	if newContext == oldContext || newInstance == oldInstance {
		t.Fatal("different session IDs shared a route or owner", oldContext, newContext, oldInstance, newInstance)
	}
	kept, err := store.retainedChats(f.run.ctx, f.self.Account, f.selfProgram)
	if err != nil || len(kept) != 2 {
		t.Fatal("retained chat bindings after reopen", kept, err)
	}
	want := map[string]string{oldContext: oldID, newContext: newID}
	for _, row := range kept {
		if row.Chat != want[row.Context] || row.Account != f.self.Account || !oasetup.SamePrograms(row.Program, f.selfProgram) {
			t.Fatal("unexpected retained binding", row)
		}
		delete(want, row.Context)
	}
	newInbox := messagesStateClient(newReader)
	if page, err := newInbox.Wait(newInstance, newContext, msg.ViewBody, "", "", 0); err != nil || page.Outcome != msg.OutcomePage || len(page.Messages) != 0 {
		t.Fatal("new inbox received the old session's message", page, err)
	}
	if page, err := newInbox.Wait(newInstance, oldContext, msg.ViewBody, "", "", 0); err != nil || page.Outcome != msg.OutcomeForbidden {
		t.Fatal("new helper could read the old inbox", page, err)
	}
	record, _, err := store.readByID(f.run.ctx, sent.MessageID)
	if err != nil || record == nil || record.Acked || record.Delivery != nil || record.ExpiresUnixMs != prepared.SendRequest.ExpiresUnixMs {
		t.Fatal("original acceptance was acknowledged, ended, or changed on reconnect", record, err)
	}

	// Reopening the exact old ID is a distinct control. Read headers only,
	// leaving the original body unacknowledged for its normal expiry.
	oldCall, _ := messages1608Call(t)
	oldReader := &messagesReceiver{host: f.reader.host, call: oldCall, ctx: f.reader.ctx}
	if _, reopened := messagesTypedChatAt(t, f, oldReader, app, oldID, title, "claude-original-reopen"); reopened != oldContext {
		t.Fatal("same session did not reopen its retained route", reopened, oldContext)
	}
	if page := oldReader.headersWait(oldContext, "", 0); page.Outcome != msg.OutcomePage || len(page.Headers) != 1 || page.Headers[0].MessageID != sent.MessageID {
		t.Fatal("original queue was lost from the exact retained address", page)
	}
	*f.now = time.UnixMilli(prepared.SendRequest.ExpiresUnixMs).Add(time.Second)
	if err := store.sweepExpiry(f.run.ctx); err != nil {
		t.Fatal("expire the unread original at its own deadline", err)
	}
	for _, header := range f.other.headersWait(source, "", 0).Headers {
		if header.MessageID == sent.MessageID && header.Delivery != nil && *header.Delivery == msg.DeliveryUndelivered &&
			header.Undelivered != nil && *header.Undelivered == msg.UndeliveredReasonExpired {
			return
		}
	}
	t.Fatal("sender never received terminal expiry for the unacknowledged original")
}

// A new vendor session started at an earlier point reaches OA as another chat
// ID under the same account, program and title. The binding carries no
// transcript or predecessor. Use the known older inbox addresses to model
// what a shared history could reveal without granting either inbox.
func TestMessagesClaudeEarlierPointSessionKeepsOlderQueuesSeparate(t *testing.T) {
	f := messagesObserveFixture(t)
	const app, title, source = "native-agent", "Release discussion", "sender"
	prior := []struct {
		id, source, instance, context, messageID string
		resumed                                  *messagesReceiver
	}{
		{id: "b259f079-b177-4c1e-a701-b3c6cb1cbd90", source: "earlier-source-one"},
		{id: "4b597d1e-8d11-4479-9d20-4d914109e461", source: "earlier-source-two"},
	}
	for i := range prior {
		chat := &prior[i]
		chat.instance, chat.context = messagesTypedChatAt(t, f, f.reader, app, chat.id, title, chat.source)
	}
	if prior[0].context == prior[1].context {
		t.Fatal("two same-title sessions shared an inbox", prior[0].context)
	}
	f.run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := f.run.d.attachApplicationV3(f.run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	if err := f.run.d.refreshMessageParties(f.run.ctx); err != nil {
		t.Fatal(err)
	}
	senderInstance, sender := messagesStateOpen(t, f, f.other, "other-agent", source)
	pin, err := f.reader.call.RetainProcess()
	if err != nil {
		t.Fatal(err)
	}
	_, subject, session, _, err := nativeInboxPeer(pin, f.run.d.now())
	pin.Close()
	if err != nil {
		t.Fatal(err)
	}
	note := msg.KindNote
	for i := range prior {
		chat := &prior[i]
		if out := f.run.d.withdrawInSession(f.run.ctx, subject, session, app, chat.instance); out.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatal("close older inbox", chat.context, out)
		}
		prepared, err := sender.Prepare(senderInstance, source, msg.PrepareRequest{
			Receiver: "app:" + app, Context: chat.context, Kind: &note, Body: "waiting in the older chat",
		})
		if err != nil || prepared.Outcome != msg.OutcomePage || prepared.Reason != "" || prepared.SendRequest == nil || prepared.SendRequest.Context != chat.context {
			t.Fatal("prepare to the retained inbox", chat.context, prepared, err)
		}
		sent, err := sender.Send(senderInstance, source, *prepared.SendRequest)
		if err != nil || sent.Outcome != msg.OutcomeSent || sent.MessageID == "" {
			t.Fatal("accept independently addressed item", chat.context, sent, err)
		}
		chat.messageID = sent.MessageID
	}
	if prior[0].messageID == prior[1].messageID {
		t.Fatal("independently addressed items shared a record", prior[0].messageID)
	}

	newReader := func() *messagesReceiver {
		t.Helper()
		call, _ := messages1608Call(t)
		return &messagesReceiver{host: f.reader.host, call: call, ctx: f.reader.ctx}
	}
	started := newReader()
	const newID = "bee7abd8-c5c6-4fee-9faa-e95834a39c62"
	newInstance, newContext := messagesTypedChatAt(t, f, started, app, newID, title, "earlier-point-new-source")
	if page := started.headersWait(newContext, "", 0); page.Outcome != msg.OutcomePage || len(page.Headers) != 0 || page.Wake != "" {
		t.Fatal("new session inherited a waiting item or wake", page)
	}
	newInbox := messagesStateClient(started)
	for i := range prior {
		chat := &prior[i]
		if newContext == chat.context || newInstance == chat.instance {
			t.Fatal("new session reused an older inbox or instance", chat.context, newContext)
		}
		if page, err := newInbox.Wait(newInstance, chat.context, msg.ViewBody, "", "", 0); err != nil || page.Outcome != msg.OutcomeForbidden || len(page.Messages) != 0 {
			t.Fatal("knowledge of an older address admitted its body", chat.context, page, err)
		}
		chat.resumed = newReader()
		if _, reopened := messagesTypedChatAt(t, f, chat.resumed, app, chat.id, title, chat.source+"-resume"); reopened != chat.context {
			t.Fatal("exact resume did not restore the older inbox", chat.context, reopened)
		}
	}
	// Read each queue after both resumes to prove each exact chat remains live
	// independently. A header read leaves its waiting body unacknowledged.
	for _, chat := range prior {
		if page := chat.resumed.headersWait(chat.context, "", 0); page.Outcome != msg.OutcomePage || len(page.Headers) != 1 || page.Headers[0].MessageID != chat.messageID {
			t.Fatal("exact resume did not retain its own waiting item", chat.context, page)
		}
		record, _, err := f.store.readByID(f.run.ctx, chat.messageID)
		if err != nil || record == nil || record.Acked || record.Delivery != nil {
			t.Fatal("waiting item was acknowledged or ended", chat.context, record, err)
		}
	}
}

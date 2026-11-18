package main

import (
	"context"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// The 2026-11-01 report that two Claude sessions could not reach each other: a bound chat
// prepares from its own receiving inbox and context, as Send carries its
// return context, so the runtime's same-app test sees the chat. An unbound
// connection prepares from its own inbox; a connection that requires a chat
// and has none prepares nothing.
func TestMessagesPrepareUsesBoundChatInbox(t *testing.T) {
	prepared := wire.SendRequest{To: "app:oa-claude-integration", Context: "chat-sibling", Kind: wire.KindNote, Body: "body", IdempotencyKey: "native-key", ExpiresUnixMs: 987654321000}
	probe := func() (*messagesProbe, func(context.Context) (nativeMessages, error)) {
		p := &messagesProbe{prepareResult: wire.PrepareResult{Outcome: wire.OutcomePage, SendRequest: &prepared}}
		return p, func(context.Context) (nativeMessages, error) {
			return wire.NewMessagesClient(&wire.MessagesDispatcher{Handler: p}), nil
		}
	}
	in := gateway.MessagesPrepareInput{Receiver: "Claude", Context: "chat-sibling", Kind: "note", Body: "body"}

	p, native := probe()
	unbound := &messagesBackend{application: "oa-claude-integration", instance: "source-instance", contextName: "source", native: native}
	if out, err := unbound.MessagesPrepare(t.Context(), in); err != nil || out.Outcome != "prepared" || p.instance != "source-instance" || p.contextName != "source" {
		t.Fatal("unbound prepare", out, err, p.instance, p.contextName)
	}

	p, native = probe()
	receiver := &messagesBackend{application: "oa-claude-integration", instance: "chat-instance", contextName: "chat-own", native: native,
		status: &messagesInboxStatus{admission: &agentToolAdmission{ready: true, admitted: true, deadline: time.Now().Add(testBound(t))}}}
	bound := &messagesBackend{application: "oa-claude-integration", instance: "source-instance", contextName: "source", native: native, requireChat: true, chatContext: "chat-own", chatReceiver: receiver}
	if out, err := bound.MessagesPrepare(t.Context(), in); err != nil || out.Outcome != "prepared" || p.instance != "chat-instance" || p.contextName != "chat-own" || p.prepareRequest.Receiver != "app:oa-claude-integration" {
		t.Fatal("bound chat prepare", out, err, p.instance, p.contextName)
	}

	p, native = probe()
	waiting := &messagesBackend{application: "oa-claude-integration", instance: "source-instance", contextName: "source", native: native, requireChat: true}
	if out, err := waiting.MessagesPrepare(t.Context(), in); err != nil || out.Outcome != "unavailable" || p.calls != 0 {
		t.Fatal("prepare before the chat binds", out, err, p.calls)
	}
}

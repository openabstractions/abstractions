package agentconn

import (
	"context"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// The runtime records a page as read by the process it answered, and that
// process's next Wait commits it. A Wait the caller cancelled (the person
// interrupted a long poll) still gets the runtime's page, which the host
// discards; the next Wait must return it, or the message is acknowledged
// without being read.
func TestMessagesWaitCancelledPageReturnsAtNextWait(t *testing.T) {
	message := wire.Message{Header: wire.Header{MessageID: "m1", From: "app:peer", FromContext: "source", To: "app:self", Context: "kept", Kind: wire.KindQuestion, ContextID: "thread", ExpiresUnixMs: 2000}, IdempotencyKey: "k1", Body: "hello"}
	p := &messagesProbe{page: wire.Page{Outcome: wire.OutcomePage, Cursor: "c1", Messages: []wire.Message{message}}}
	b := &messagesBackend{instance: "actual", contextName: "kept", native: func(context.Context) (nativeMessages, error) {
		return wire.NewMessagesClient(&wire.MessagesDispatcher{Handler: p}), nil
	}}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if first, err := b.MessagesWait(cancelled, gateway.MessagesWaitInput{WaitMs: 25000}); err != nil || p.calls != 1 || len(first.Messages) != 1 {
		t.Fatal(first, err, p.calls)
	}
	// The runtime would commit c1 at its next Wait and answer nothing more.
	p.page = wire.Page{Outcome: wire.OutcomePage, Messages: []wire.Message{}}
	out, err := b.MessagesWait(context.Background(), gateway.MessagesWaitInput{WaitMs: 25000})
	if err != nil || out.Cursor != "c1" || len(out.Messages) != 1 || out.Messages[0].Header.MessageID != "m1" || p.calls != 1 {
		t.Fatalf("the cancelled page was lost: %+v calls=%d err=%v", out, p.calls, err)
	}
	// Returned once; the following Wait asks the runtime, which commits it.
	if out, _ := b.MessagesWait(context.Background(), gateway.MessagesWaitInput{}); len(out.Messages) != 0 || p.calls != 2 {
		t.Fatalf("the page was returned twice: %+v calls=%d", out, p.calls)
	}
}

// The runtime binds read state to the process and the inbox context, and a
// re-admission after a runtime restart renews only the presence instance. The
// held page therefore survives a renewed instance and a rebuilt receiver of
// the same chat, and it never reaches another context.
func TestMessagesWaitCancelledPageSurvivesRenewedInstance(t *testing.T) {
	message := wire.Message{Header: wire.Header{MessageID: "m1", From: "app:peer", FromContext: "source", To: "app:self", Context: "kept", Kind: wire.KindQuestion, ContextID: "thread", ExpiresUnixMs: 2000}, IdempotencyKey: "k1", Body: "hello"}
	p := &messagesProbe{page: wire.Page{Outcome: wire.OutcomePage, Cursor: "c1", Messages: []wire.Message{message}}}
	native := func(context.Context) (nativeMessages, error) {
		return wire.NewMessagesClient(&wire.MessagesDispatcher{Handler: p}), nil
	}
	b := &messagesBackend{instance: "actual", contextName: "kept", status: new(messagesInboxStatus), native: native}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if first, err := b.MessagesWait(cancelled, gateway.MessagesWaitInput{WaitMs: 25000}); err != nil || len(first.Messages) != 1 {
		t.Fatal(first, err)
	}
	p.page = wire.Page{Outcome: wire.OutcomePage, Messages: []wire.Message{}}
	other := &messagesBackend{instance: "actual", contextName: "other", native: native, unanswered: b.unansweredPages()}
	if out, _ := other.MessagesWait(context.Background(), gateway.MessagesWaitInput{}); len(out.Messages) != 0 || p.calls != 2 {
		t.Fatalf("another context received the held page: %+v", out)
	}
	b.status.setInstance("renewed")
	rebuilt := &messagesBackend{contextName: "kept", status: b.status, native: native, unanswered: b.unansweredPages()}
	if out, _ := rebuilt.MessagesWait(context.Background(), gateway.MessagesWaitInput{}); out.Cursor != "c1" || len(out.Messages) != 1 || p.calls != 2 {
		t.Fatalf("a renewed instance lost the cancelled page: %+v calls=%d", out, p.calls)
	}
}

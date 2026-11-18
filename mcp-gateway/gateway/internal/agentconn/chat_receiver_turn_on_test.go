package agentconn

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
)

// A host chat's own receiver whose inbox open is refused because its app is
// not turned on opens again by itself after Turn on, with no tool call and
// no restart of the helper: it waits on the Turn on retry timer.
func TestChatReceiverNotTurnedOnOpensAgainAfterTurnOn(t *testing.T) {
	ctx := testCaller(t)
	address := fixtureNativeChatContext(codexAttachThread)
	source := newAgentToolAdmission()
	source.Confirm(time.Now().Add(testBound(t)))
	var open atomic.Bool
	var parkedForTurnOn atomic.Int32
	parkedSignal := make(chan struct{}, 64)
	parkTurnOnObserved = func(time.Duration) { parkedForTurnOn.Add(1); parkedSignal <- struct{}{} }
	t.Cleanup(func() { parkTurnOnObserved = nil })
	refused, opened := make(chan struct{}, 64), make(chan string, 1)
	refusal := chatpresence.At(chatpresence.StepInboxOpen, &chatpresence.InboxOutcomeError{Outcome: msg.OutcomeForbidden, Reason: appNotTurnedOnReason})
	b := &messagesBackend{
		application: "oa-claude-integration", instance: "source-instance", contextName: "source",
		chatID: codexAttachThread, requireChat: true,
		status: &messagesInboxStatus{admission: source, recovery: &upgradePresenceFixture{current: 1, changed: make(chan struct{})}},
		native: func(context.Context) (nativeMessages, error) {
			return &chatAllocationOutcomeProbe{statusMessagesProbe: new(statusMessagesProbe),
				result: msg.ChatInboxChange{Outcome: msg.OutcomePage, Context: address}}, nil
		},
		chatPresence: func(ctx context.Context, contextName string, status *messagesInboxStatus, ready func(string), _ bool) error {
			if !open.Load() {
				refused <- struct{}{}
				return refusal
			}
			status.admission.Confirm(time.Now().Add(testBound(t)))
			ready(contextName)
			opened <- contextName
			<-ctx.Done()
			return ctx.Err()
		},
	}
	stop, err := b.followChatReceiver(ctx, func(context.Context, *messagesBackend) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	refusals := 0
wait:
	for {
		select {
		case <-refused:
			refusals++
		case <-parkedSignal:
			break wait
		case <-ctx.Done():
			t.Fatalf("the chat's receiver never waited for Turn on after %d refusals", refusals)
		}
	}
	open.Store(true)
	select {
	case got := <-opened:
		if got != address {
			t.Fatalf("the chat opened %q, want %q", got, address)
		}
		if parkedForTurnOn.Load() == 0 {
			t.Fatal("the chat's receiver opened again without waiting for Turn on")
		}
	case <-ctx.Done():
		t.Fatal("the chat's receiver did not open again after Turn on")
	}
}

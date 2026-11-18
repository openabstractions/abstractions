package agentconn

import (
	"context"
	"strings"
	"testing"
	"time"
)

// Two processes on one book (an old and a new gateway during an update) that
// both meet the same unpointed ticket hand it to the queue once: the second
// pointer is refused, so one message wakes the chat once.
func TestSharedUnpointedTicketIsPointedOnce(t *testing.T) {
	_, ctx, _ := mainDiagnosticFixture(t)
	binding := codexReceiverTestBinding(t)
	chat := "chat-" + strings.Repeat("6", 48)
	wake := strings.Repeat("0", 19) + "8"
	first, err := openTurnWakeReceipt(ctx, "oa-codex-integration", chat, binding.thread)
	if err != nil {
		t.Fatal(err)
	}
	second, err := openTurnWakeReceipt(ctx, "oa-codex-integration", chat, binding.thread)
	if err != nil {
		t.Fatal(err)
	}
	a, errA := first.Reserve(ctx, wake)
	b, errB := second.Reserve(ctx, wake)
	if errA != nil || errB != nil {
		t.Fatal(errA, errB)
	}
	textA, _ := first.Pointer(ctx, a, "")
	textB, _ := second.Pointer(ctx, b, "")
	if textA != "" && textB != "" {
		t.Fatalf("one wake's ticket was handed to the queue twice: %q and %q", textA, textB)
	}
}

// A leftover reservation older than the read lease is not reused: the turn
// its pointer starts must be able to read the message.
func TestReusedTicketCanStillBeRead(t *testing.T) {
	_, ctx, _ := mainDiagnosticFixture(t)
	binding := codexReceiverTestBinding(t)
	chat := "chat-" + strings.Repeat("6", 48)
	wake := strings.Repeat("0", 19) + "9"
	at := time.Now()
	clock := func() time.Time { return at }
	before, err := openTurnWakeReceipt(ctx, "oa-codex-integration", chat, binding.thread, clock)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := before.Reserve(ctx, wake); err != nil {
		t.Fatal(err)
	}
	at = at.Add(wakeTicketLease + time.Minute)
	after, err := openTurnWakeReceipt(ctx, "oa-codex-integration", chat, binding.thread, clock)
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := after.Reserve(ctx, wake)
	if err != nil {
		t.Fatal(err)
	}
	if text, err := after.Pointer(ctx, ticket, ""); err != nil || text == "" {
		t.Fatal(text, err)
	}
	if got, ok, err := after.ConfirmChatWake(ctx, ticket); err != nil || !ok || got != wake {
		t.Fatalf("the turn the reused ticket starts cannot read its wake: %q %t %v", got, ok, err)
	}
}

// A queue process that did not start within its caller's limit gives its
// ticket back, so the next attempt queues the wake.
func TestWithdrawAfterTheCallLimitFreesTheWake(t *testing.T) {
	_, ctx, _ := mainDiagnosticFixture(t)
	binding := codexReceiverTestBinding(t)
	chat := "chat-" + strings.Repeat("6", 48)
	wake := strings.Repeat("0", 19) + "6"
	state, err := openTurnWakeReceipt(ctx, "oa-codex-integration", chat, binding.thread)
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := state.Reserve(ctx, wake)
	if err != nil {
		t.Fatal(err)
	}
	if text, err := state.Pointer(ctx, ticket, ""); err != nil || text == "" {
		t.Fatal(text, err)
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()
	_ = state.Withdraw(ended, wake)
	if next, err := state.Reserve(ctx, wake); err != nil || next == "" {
		t.Fatalf("a withdrawal after the call limit left the wake blocked: %q %v", next, err)
	}
}

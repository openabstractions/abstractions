package agentconn

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// A reservation whose queue never started, from this process or from one
// before a restart or an update, never blocks the wake it was made for: the
// next attempt gets the same ticket. A ticket handed to the queue is never
// handed out twice.
func TestLeftoverWakeReservationDoesNotBlockTheWake(t *testing.T) {
	_, ctx, _ := mainDiagnosticFixture(t)
	binding := codexReceiverTestBinding(t)
	chat := "chat-" + strings.Repeat("6", 48)
	wake := strings.Repeat("0", 19) + "7"
	before, err := openTurnWakeReceipt(ctx, "oa-codex-integration", chat, binding.thread)
	if err != nil {
		t.Fatal(err)
	}
	left, err := before.Reserve(ctx, wake)
	if err != nil || left == "" {
		t.Fatal(left, err)
	}
	// The process that reserved it ends before its queue starts; a new one
	// opens the same book.
	after, err := openTurnWakeReceipt(ctx, "oa-codex-integration", chat, binding.thread)
	if err != nil {
		t.Fatal(err)
	}
	again, err := after.Reserve(ctx, wake)
	if err != nil || again != left {
		t.Fatalf("a leftover reservation blocked its wake: ticket %q, err %v; want %q", again, err, left)
	}
	if text, err := after.Pointer(ctx, again, ""); err != nil || text == "" {
		t.Fatal(text, err)
	}
	if third, err := after.Reserve(ctx, wake); !errors.Is(err, errWakeAlreadyIssued) {
		t.Fatalf("a ticket handed to the queue was handed out again: %q, %v", third, err)
	}
}

// A receiver whose next wake meets a reservation left by an attempt that did
// not start queues that wake once, at its first try.
func TestReceiverQueuesWakeAfterLeftoverReservation(t *testing.T) {
	shortenAgentTiming(t)
	var mu sync.Mutex
	var logged strings.Builder
	prior := messagesCauseLog
	messagesCauseLog = lockedWriter{&mu, &logged}
	t.Cleanup(func() { messagesCauseLog = prior })
	runtime, queue := newChaosRuntime(), new(chaosQueue)
	h := chaosStart(t, runtime, queue, 0)
	runtime.deliver()
	woken(t, queue, 1)
	h.consumePointer(queue)
	runtime.mu.Lock()
	var chat string
	for name := range runtime.woken {
		chat = name
	}
	next := fmt.Sprintf("%020d", runtime.revision+1)
	runtime.mu.Unlock()
	state, err := openTurnWakeReceipt(h.diagCtx, "oa-codex-integration", chat, h.thread)
	if err != nil {
		t.Fatal(err)
	}
	if ticket, err := state.Reserve(h.diagCtx, next); err != nil || ticket == "" {
		t.Fatal(ticket, err)
	}
	runtime.deliver()
	deadline := time.Now().Add(testBound(t))
	for {
		if total, _ := queue.snapshot(); total == 2 {
			break
		}
		mu.Lock()
		refused := strings.Contains(logged.String(), "queue_not_started_cause")
		mu.Unlock()
		if refused || time.Now().After(deadline) {
			t.Fatalf("the wake after a leftover reservation did not queue at its first try:\n%s", logged.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if total, _ := queue.snapshot(); total != 2 {
		t.Fatal("a wake was queued twice", total)
	}
}

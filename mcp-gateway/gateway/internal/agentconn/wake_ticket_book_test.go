package agentconn

import (
	"crypto/rand"
	"fmt"
	"strings"
	"testing"
	"time"
)

// A body read in a chat that holds no ticket records no thread. Before the
// fix every such read stored an empty thread, and once the book held 64 the
// next new thread's eviction indexed an empty row and panicked the helper.
func TestWakeTicketBookReadsWithoutTicketsKeepNoThread(t *testing.T) {
	_, ctx, _ := mainDiagnosticFixture(t)
	chat := "chat-" + strings.Repeat("7", 48)
	for n := range wakeTicketThreads + 2 {
		state, err := chatWakeReceiptWithRandom(ctx, "oa-claude-integration", chat, fmt.Sprintf("session-%d", n), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok, err := state.ConfirmChatWake(ctx, ""); err != nil || ok {
			t.Fatal("a read without a ticket confirmed a wake", n, ok, err)
		}
	}
	state, err := chatWakeReceiptWithRandom(ctx, "oa-claude-integration", chat, "session-last", rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if ticket, err := state.Reserve(ctx, "0001"); err != nil || !validCodexWakeTicket(ticket) {
		t.Fatal("the book refused a ticket after ticketless reads", ticket, err)
	}
}

// A ticket read takes a ticket of the reading mailbox within its lease. A
// helper of the same chat with another mailbox reads nothing, and an exact
// ticket past the lease is refused like a ticketless read.
func TestWakeTicketReadMatchesMailboxWithinLease(t *testing.T) {
	_, ctx, _ := mainDiagnosticFixture(t)
	at := time.Unix(1000000, 0)
	open := func(mailbox string) *wakeTicketState {
		t.Helper()
		state, err := chatWakeReceiptWithRandom(ctx, "oa-claude-integration", "chat-"+strings.Repeat(mailbox, 48), "session-a", rand.Reader, func() time.Time { return at })
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	mine, other := open("1"), open("2")
	issue := func(wake string) string {
		t.Helper()
		ticket, err := mine.Reserve(ctx, wake)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := mine.Pointer(ctx, ticket, ""); err != nil {
			t.Fatal(err)
		}
		return ticket
	}
	first := issue("0001")
	for _, ticket := range []string{first, ""} {
		if _, ok, err := other.ConfirmChatWake(ctx, ticket); ok || err != nil {
			t.Fatal("another mailbox read the ticket", ticket, ok, err)
		}
	}
	if wake, ok, err := mine.ConfirmChatWake(ctx, first); !ok || err != nil || wake != "0001" {
		t.Fatal("the ticket's own mailbox could not read it", wake, ok, err)
	}
	second := issue("0002")
	at = at.Add(wakeTicketLease)
	if _, ok, err := mine.ConfirmChatWake(ctx, second); ok || err != nil {
		t.Fatal("an exact ticket outlived its lease", ok, err)
	}
}

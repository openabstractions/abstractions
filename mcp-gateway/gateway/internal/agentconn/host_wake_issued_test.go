package agentconn

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"
)

// A ticket HostWakePointer put in a pointer is known for its chat when the
// tickets are opened again, as a restarted helper opens them; a ticket no
// wake of the chat carried, and the same ticket for another chat, are not.
func TestHostWakeIssuedKnowsTicketsAfterARestart(t *testing.T) {
	state := t.TempDir()
	pointer, err := HostWakePointer(t.Context(), "codex", state, "inbox-1", "thread-1", "wake-1")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`ticket ([0-9a-f]{8})`).FindStringSubmatch(pointer)
	if match == nil {
		t.Fatalf("pointer %q carries no ticket", pointer)
	}
	for _, c := range []struct {
		chat, ticket string
		want         bool
	}{
		{"thread-1", match[1], true},
		{"thread-1", "0badf00d", false},
		{"thread-2", match[1], false},
	} {
		known, err := HostWakeIssued(t.Context(), "codex", state, "inbox-1", c.chat, c.ticket)
		if err != nil || known != c.want {
			t.Errorf("HostWakeIssued(%s, %s) = %v, %v; want %v", c.chat, c.ticket, known, err, c.want)
		}
	}
}

// Six wakes whose turns never read their pointers, half an hour apart, as
// when clearing the program's queue keeps failing, all stay known, so one
// later pass can take all six texts out. The book stays one every release
// reads.
func TestHostWakeIssuedKeepsQueuedTickets(t *testing.T) {
	state := t.TempDir()
	root, _, err := setupIdentity(t.Context(), state, true)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	at := time.Now()
	clock := func() time.Time { return at }
	var tickets []string
	for i := range 6 {
		book, err := newWakeReceiptAt(root, "codex", "inbox-1", "thread-1", rand.Reader, false, clock)
		if err != nil {
			t.Fatal(err)
		}
		tk, err := book.Reserve(t.Context(), "wake-"+string(rune('a'+i)))
		if err != nil || tk == "" {
			t.Fatalf("wake %d: %q, %v", i, tk, err)
		}
		if _, err := book.Pointer(t.Context(), tk, ""); err != nil {
			t.Fatal(err)
		}
		tickets = append(tickets, tk)
		at = at.Add(wakeTicketLease + time.Minute)
	}
	for _, tk := range tickets {
		if known, err := HostWakeIssued(t.Context(), "codex", state, "inbox-1", "thread-1", tk); err != nil || !known {
			t.Errorf("ticket %s of a queued wake is forgotten: %v, %v", tk, known, err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(state, "wake-tickets.json"))
	if err != nil || len(raw) > 64<<10 {
		t.Fatalf("book: %d bytes, %v", len(raw), err)
	}
}

// An older queued ticket the book keeps holds back no later wake: a new
// message's wake gets its ticket, and once the queued ticket's lease ends a
// wake with the same key gets a new one; inside the lease it stays refused.
func TestKeptQueuedTicketHoldsBackNoLaterWake(t *testing.T) {
	state := t.TempDir()
	root, _, err := setupIdentity(t.Context(), state, true)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	at := time.Now()
	clock := func() time.Time { return at }
	book, err := newWakeReceiptAt(root, "codex", "inbox-1", "thread-1", rand.Reader, false, clock)
	if err != nil {
		t.Fatal(err)
	}
	queued, err := book.Reserve(t.Context(), "wake-q")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := book.Pointer(t.Context(), queued, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := book.Reserve(t.Context(), "wake-q"); err != errWakeAlreadyIssued {
		t.Fatalf("same wake inside the lease: %v", err)
	}
	for i := range wakeTicketsPerThread {
		tk, err := book.Reserve(t.Context(), "wake-"+string(rune('a'+i)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := book.Pointer(t.Context(), tk, ""); err != nil {
			t.Fatal(err)
		}
	}
	at = at.Add(wakeTicketLease + time.Minute)
	if tk, err := book.Reserve(t.Context(), "wake-new"); err != nil || tk == "" {
		t.Fatalf("a new message's wake: %q, %v", tk, err)
	}
	if tk, err := book.Reserve(t.Context(), "wake-q"); err != nil || tk == "" || tk == queued {
		t.Fatalf("the queued wake after its lease: %q, %v", tk, err)
	}
}

//go:build windows

package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// A woken turn that ends without reading leaves the chat unread, as a
// parked helper's turn does. The same helper is offered the chat's waiting
// wake again only after a growing pause from its last offer: 1, 4 and 24
// hours. A new message wakes it at once and keeps the pause count. Messages
// that arrive together give one wake, the newest key, and the unread count
// keeps every message in view. A page read, a helper's statement that its turn
// did not start, or a readmitted helper starts over at once.
func TestUnreadWokenTurnIsNotWokenAgainByTime(t *testing.T) {
	f := messagesObserveFixture(t)
	instanceA, chatA := messagesTypedChatAt(t, f, f.reader, "native-agent", "chat-a", "Chat A", fmt.Sprintf("source-a-%d", time.Now().UnixNano()))
	instanceB, chatB := messagesTypedChatAt(t, f, f.other, "other-agent", "chat-b", "Chat B", fmt.Sprintf("source-b-%d", time.Now().UnixNano()))
	start := *f.now
	note := func(key string) {
		t.Helper()
		sent, err := f.reader.Send(instanceA, chatA, msg.SendRequest{To: "app:other-agent", Context: chatB, Kind: msg.KindNote, Subject: key, Body: key, IdempotencyKey: key, ExpiresUnixMs: start.Add(72 * time.Hour).UnixMilli()})
		if err != nil || sent.Outcome != msg.OutcomeSent {
			t.Fatal(sent, err)
		}
	}
	wakeAt := func(after time.Duration) string {
		t.Helper()
		*f.now = start.Add(after)
		return f.other.headersWait(chatB, "", 0).Wake
	}
	note("first")
	first := wakeAt(0)
	if first == "" {
		t.Fatal("the first note offers no wake")
	}
	if again := wakeAt(time.Minute); again != first {
		t.Fatal("within the lease the helper is not offered the same wake", again)
	}
	for _, quiet := range []time.Duration{30 * time.Minute, 59 * time.Minute} {
		if got := wakeAt(quiet); got != "" {
			t.Fatal("woken again at", quiet, got)
		}
	}
	if got := wakeAt(time.Hour); got != first {
		t.Fatal("no second wake after one hour", got)
	}
	*f.now = start.Add(90 * time.Minute)
	note("second")
	note("second-b")
	note("second-c")
	second := wakeAt(90 * time.Minute)
	if second == "" || second <= first {
		t.Fatal("new messages at a helper that did not read wait behind the older one", second, first)
	}
	if again := wakeAt(91 * time.Minute); again != second {
		t.Fatal("messages that arrived together give more than one wake", again, second)
	}
	for _, at := range []struct {
		after time.Duration
		woken bool
	}{{2 * time.Hour, false}, {5*time.Hour + 29*time.Minute, false}, {5*time.Hour + 30*time.Minute, true}, {6 * time.Hour, false}, {29*time.Hour + 29*time.Minute, false}, {29*time.Hour + 30*time.Minute, true}, {30 * time.Hour, false}} {
		got := wakeAt(at.after)
		if (got != "") != at.woken || got != "" && got != second {
			t.Fatal("at", at.after, "the wake is", got, "want woken", at.woken)
		}
	}
	page := f.other.headersWait(chatB, "", 0)
	if page.Unread == nil || *page.Unread != 4 {
		t.Fatal("the unread notes left the chat's view", page.Unread)
	}
	// A readmitted helper is another process: offered at once.
	binding, _, _ := strings.Cut(first, "-")
	if got, _ := f.store.wakeOffers.offer(binding, "readmitted", []string{first}, f.store.now()); got != first {
		t.Fatal("a readmitted helper is not offered the waiting wake")
	}
	// A helper whose program could not start the turn says so: offered at once.
	failed := msg.WakeBlockedWakeFailed
	if got, err := f.other.TurnWakeWithBlocked(instanceB, chatB, "", &failed); err != nil || got.Outcome != msg.OutcomePage {
		t.Fatal(got, err)
	}
	retried := wakeAt(31 * time.Hour)
	if retried == "" {
		t.Fatal("a wake that started no turn is not offered again")
	}
	// The turn reads every note; the next note wakes the chat at once.
	if body, err := f.other.Wait(instanceB, chatB, msg.ViewBody, "", "", 0); err != nil || body.Outcome != msg.OutcomePage || len(body.Messages) != 4 {
		t.Fatal(body, err)
	}
	if _, err := f.other.Wait(instanceB, chatB, msg.ViewBody, "", "", 0); err != nil {
		t.Fatal(err)
	}
	note("third")
	if next := wakeAt(31*time.Hour + time.Minute); next == "" || next <= retried {
		t.Fatal("a chat that read is not woken for a new message", next, retried)
	}
}

// A woken turn that starts and reads nothing leaves the count of new
// wakes in place: the fourth new note at a helper that never reads waits.
// A body read between them starts the count over, and each goes out at once.
func TestWokenTurnStartWithoutReadKeepsTheCount(t *testing.T) {
	for _, reads := range []bool{false, true} {
		f := messagesObserveFixture(t)
		instanceA, chatA := messagesTypedChatAt(t, f, f.reader, "native-agent", "chat-a", "Chat A", fmt.Sprintf("source-a-%d", time.Now().UnixNano()))
		instanceB, chatB := messagesTypedChatAt(t, f, f.other, "other-agent", "chat-b", "Chat B", fmt.Sprintf("source-b-%d", time.Now().UnixNano()))
		start := *f.now
		for i := range 4 {
			*f.now = start.Add(time.Duration(i) * time.Minute)
			key := fmt.Sprintf("note-%d", i)
			sent, err := f.reader.Send(instanceA, chatA, msg.SendRequest{To: "app:other-agent", Context: chatB, Kind: msg.KindNote, Subject: key, Body: key, IdempotencyKey: key, ExpiresUnixMs: start.Add(72 * time.Hour).UnixMilli()})
			if err != nil || sent.Outcome != msg.OutcomeSent {
				t.Fatal(sent, err)
			}
			wake := f.other.headersWait(chatB, "", 0).Wake
			if want := reads || i < messageWakeNewOffers; (wake != "") != want {
				t.Fatal("reads", reads, "note", i+1, "wake", wake, "want offered", want)
			}
			if wake == "" {
				continue
			}
			if got, err := f.other.TurnWake(instanceB, chatB, wake); err != nil || got.Outcome != msg.OutcomePage {
				t.Fatal(got, err)
			}
			if reads {
				if body, err := f.other.Wait(instanceB, chatB, msg.ViewBody, "", "", 0); err != nil || body.Outcome != msg.OutcomePage {
					t.Fatal(body, err)
				}
			}
		}
	}
}

// Five messages arrive during a five-minute person's turn. When it ends,
// with the end signal Claude and Codex send or without one as OpenCode
// does, the newest is offered at once.
func TestPersonTurnEndOffersTheWaitingWakeAtOnce(t *testing.T) {
	for _, signalled := range []bool{true, false} {
		f := messagesObserveFixture(t)
		instanceA, chatA := messagesTypedChatAt(t, f, f.reader, "native-agent", "chat-a", "Chat A", fmt.Sprintf("source-a-%d", time.Now().UnixNano()))
		instanceB, chatB := messagesTypedChatAt(t, f, f.other, "other-agent", "chat-b", "Chat B", fmt.Sprintf("source-b-%d", time.Now().UnixNano()))
		start := *f.now
		if got, err := f.other.PersonTurn(instanceB, chatB); err != nil || got.Outcome != msg.OutcomePage {
			t.Fatal(got, err)
		}
		var newest string
		for i := range 5 {
			*f.now = start.Add(time.Duration(i) * time.Minute)
			key := fmt.Sprintf("busy-%d", i)
			sent, err := f.reader.Send(instanceA, chatA, msg.SendRequest{To: "app:other-agent", Context: chatB, Kind: msg.KindNote, Subject: key, Body: key, IdempotencyKey: key, ExpiresUnixMs: start.Add(72 * time.Hour).UnixMilli()})
			if err != nil || sent.Outcome != msg.OutcomeSent {
				t.Fatal(sent, err)
			}
			newest = f.other.headersWait(chatB, "", 0).Wake
		}
		*f.now = start.Add(5 * time.Minute)
		if signalled {
			if got, err := f.other.TurnWake(instanceB, chatB, ""); err != nil || got.Outcome != msg.OutcomePage {
				t.Fatal(got, err)
			}
		}
		page := f.other.headersWait(chatB, "", 0)
		if page.Wake == "" || page.Wake != newest || page.Unread == nil || *page.Unread != 5 {
			t.Fatal("end signalled", signalled, ": the waiting messages give no wake after the person's turn", page.Wake, newest, page.Unread)
		}
	}
}

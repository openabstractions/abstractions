package main

import (
	"slices"
	"sync/atomic"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// TestWakeOffersPauseAnUnreadChatAndNeverAWorkingPair: the real runtime,
// store and Rights, with the chat's record per tool level and the store's
// clock moved by the test.
//
//   - A working pair: A, with the person's full-tools rule, and B, without
//     it, write in turns. Each message is offered at once and its turn reads
//     it alone at its own level, past the three new offers.
//   - A chat that never reads: three new messages are offered at once, the
//     fourth waits, and the newest is offered again one, four and 24 hours
//     after the last offer, then every 24 hours.
//   - A read starts the offers over: the next message is offered at once.
//   - A headers read does no more work however much time has passed: its
//     store reads 53 hours and a year later are at most those an hour later.
func TestWakeOffersPauseAnUnreadChatAndNeverAWorkingPair(t *testing.T) {
	r := fullToolsRuntime(t)
	store := r.f.other.host.messages
	receiverSubject := rwire.Subject{Account: r.f.otherSubject.Account, Program: r.f.otherProgram}
	if err := r.f.run.f.a.rights.policy.Set(receiverSubject, grants.ApplicationMessageFullToolsAction, grants.MessageFullToolsChatResource("native-agent", "source"), true); err != nil {
		t.Fatal(err)
	}
	// The run outlives the 60-second presence lease; both chats renew it
	// between calls, as their helpers do.
	renewSender := messagesStateRenewing(t, r.f, r.f.reader, "native-agent", "source", r.si)
	renewReceiver := messagesStateRenewing(t, r.f, r.f.other, "other-agent", "target", r.ri)
	renew := func() { renewSender(); renewReceiver() }
	// The store's record and event reads while measuring is on.
	var measuring atomic.Bool
	var reads atomic.Int64
	store.inspect = func(kind string, n int) {
		if measuring.Load() && (kind == "record_read" || kind == "event_references") {
			reads.Add(int64(n))
		}
	}
	senderB := messageActor{Account: r.f.self.Account, Program: r.f.selfProgram, Application: "native-agent", Context: "source-b"}
	send := func(from, id string) {
		t.Helper()
		renew()
		request := messagesStateRequest(r.f, id, msg.KindNote)
		request.ExpiresUnixMs = r.f.now.Add(6 * 24 * time.Hour).UnixMilli()
		if from == "a" {
			if out, err := r.sender.Send(r.si, "source", request); err != nil || out.Outcome != msg.OutcomeSent {
				t.Fatal(id, out, err)
			}
			return
		}
		if out := store.accept(r.f.run.ctx, senderB, r.f.otherProgram, request, false, ""); out.Outcome != msg.OutcomeSent {
			t.Fatal(id, out)
		}
	}
	offered := func() string {
		t.Helper()
		renew()
		page, err := r.receiver.Wait("", "target", msg.ViewHeaders, "", "", 0)
		if err != nil || page.Outcome != msg.OutcomePage {
			t.Fatal("headers", page, err)
		}
		return page.Wake
	}
	read := func() []string {
		t.Helper()
		renew()
		page, err := r.receiver.Wait(r.ri, "target", msg.ViewBody, "", "", 0)
		if err != nil || page.Outcome != msg.OutcomePage {
			t.Fatal("read", page, err)
		}
		return runPageBodies(page)
	}
	later := func(d time.Duration) { *r.f.now = r.f.now.Add(d) }

	// The working pair.
	for i, id := range []string{"a1", "b1", "a2", "b2", "a3", "b3"} {
		send(id[:1], id)
		wake := offered()
		if wake == "" {
			t.Fatalf("message %d (%s) of a working pair was not offered at once", i+1, id)
		}
		if out, err := r.receiver.TurnWake(r.ri, "target", wake); err != nil || out.Outcome != msg.OutcomePage {
			t.Fatal("TurnWake", id, out, err)
		}
		if got := read(); !slices.Equal(got, []string{"dummy " + id}) {
			t.Fatal("turn for", id, "read", got)
		}
		if out, err := r.receiver.TurnWake(r.ri, "target", ""); err != nil || out.Outcome != msg.OutcomePage {
			t.Fatal("turn end", id, out, err)
		}
	}

	// The chat stops reading: three new messages are offered at once.
	var last string
	for _, id := range []string{"n1", "n2", "n3"} {
		send("a", id)
		wake := offered()
		if wake == "" || wake == last {
			t.Fatalf("new message %s was not offered at once: %q after %q", id, wake, last)
		}
		last = wake
	}
	send("a", "n4")
	if wake := offered(); wake != "" {
		t.Fatal("the fourth new message of a chat that does not read was offered at once", wake)
	}
	pause := func(gap time.Duration) {
		t.Helper()
		later(gap - time.Minute)
		if wake := offered(); wake != "" {
			t.Fatalf("offered %v before its %v pause ended", wake, gap)
		}
		later(time.Minute)
		if wake := offered(); wake == "" || wake <= last {
			t.Fatalf("the newest message was not offered after the %v pause: %q", gap, wake)
		}
	}
	// The first pause counts from the third offer.
	pause(time.Hour)
	pause(4 * time.Hour)
	pause(24 * time.Hour)
	pause(24 * time.Hour)


	// A read starts the offers over.
	if got := read(); !slices.Equal(got, []string{"dummy n1", "dummy n2", "dummy n3", "dummy n4"}) {
		t.Fatal("the person's read", got)
	}
	send("a", "n5")
	if wake := offered(); wake == "" {
		t.Fatal("after a read the next message was not offered at once")
	}

	// The work of one headers read of one unread message does not grow with
	// the time passed. Messages live at most a week: the year's read finds a
	// message sent an hour before it.
	work := func() int64 {
		t.Helper()
		renew()
		reads.Store(0)
		measuring.Store(true)
		offered()
		measuring.Store(false)
		return reads.Load()
	}
	later(time.Hour)
	hour := work()
	if hour == 0 {
		t.Fatal("a headers read of an unread message counted no store read")
	}
	later(53 * time.Hour)
	if got := work(); got != hour {
		t.Fatalf("a headers read 53 hours later read the store %d times, %d one hour later", got, hour)
	}
	later(365*24*time.Hour - time.Hour)
	send("a", "n6")
	later(time.Hour)
	// The week-old records and events have expired: the year's read reads
	// its one message and no more than the hour's read.
	if got := work(); got == 0 || got > hour {
		t.Fatalf("a headers read a year later read the store %d times, %d one hour later", got, hour)
	}
}

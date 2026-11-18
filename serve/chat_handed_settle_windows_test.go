package main

import (
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// A refused helper's chat that the app's next helper opens stays the old
// helper's until the next helper settles. Through the real inbox calls: the
// next helper opens the chat, which hands it over; its first read of the
// chat settles it, and the old helper is released for good. Its normal
// withdraw then closes the chat, and a waiting message finds it closed:
// nobody holds it. A next helper that withdraws before it reads also
// releases the old helper.
func TestHandedChatIsTheNextHelpersOnceItReadsIt(t *testing.T) {
	for _, reads := range []bool{true, false} {
		name := "reads then withdraws"
		if !reads {
			name = "withdraws without reading"
		}
		t.Run(name, func(t *testing.T) {
			f := messagesObserveFixture(t)
			const application = "native-agent"
			instance, canonical := messagesTypedChatAt(t, f, f.reader, application, "handed-chat", "Handed", "source-next")
			old := runningOtherProcess(t)
			d := f.run.d
			d.mu.Lock()
			if d.reconnect.scanned == nil {
				d.reconnect.scanned = map[string]bool{}
			}
			d.reconnect.scanned[application] = true
			d.reconnectRetiredLocked(&nativeInbox{application: application, context: canonical, process: old}, false, "refused")
			d.mu.Unlock()
			// The next helper's open of the chat hands it over.
			claim := msg.ChatBinding{ChatID: "handed-chat", ChatTitle: "Handed", SourceInstance: instance}
			if out, err := f.reader.InboxOpenChat(instance, "source-next", "", claim); err != nil || out.Outcome != msg.OutcomeOpened || out.Context != canonical {
				t.Fatal(out, err)
			}
			d.mu.Lock()
			handed := 0
			for _, c := range d.reconnect.candidates[application] {
				handed += len(c.handed)
			}
			d.mu.Unlock()
			if handed != 1 {
				t.Fatalf("the open by the next helper left %d handed chats, want 1", handed)
			}
			if reads {
				if page, err := f.reader.Wait(instance, canonical, msg.ViewBody, "", "", 0); err != nil || page.Outcome == msg.OutcomeForbidden {
					t.Fatal("the next helper could not read its chat", page, err)
				}
				d.mu.Lock()
				left := len(d.reconnect.candidates[application])
				d.mu.Unlock()
				if left != 0 {
					t.Fatalf("the next helper read its chat and the old helper still holds it (%d candidates)", left)
				}
			}
			pin, err := f.reader.call.RetainProcess()
			if err != nil {
				t.Fatal(err)
			}
			_, subject, session, _, err := nativeInboxPeer(pin, time.Now())
			pin.Close()
			if err != nil {
				t.Fatal(err)
			}
			if out := d.withdrawInSession(f.run.ctx, subject, session, application, instance); out.Outcome != wire.ApplicationOutcomeApplied {
				t.Fatal(out)
			}
			d.mu.Lock()
			left := len(d.reconnect.candidates[application])
			d.mu.Unlock()
			if left != 0 {
				t.Fatalf("the old helper still holds the chat after its next helper settled and withdrew (%d candidates)", left)
			}
			if chatReconnects(t, d, application, canonical) {
				t.Fatal("the chat reads reconnecting after the next helper settled and withdrew")
			}
			if live, why := d.messageReceiverLive(f.run.ctx, application, canonical); live || why == "" {
				t.Fatalf("a message for the closed chat reads %v %q", live, why)
			}
		})
	}
}

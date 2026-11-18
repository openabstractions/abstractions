package main

import (
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// A registration write withdraws the published roles until it ends, as a
// woken turn's helper registering does. A listing at that moment still lists
// the closed chat: a send to it is prepared and accepted.
func TestClosedChatListsWhileRolesAreReadAgain(t *testing.T) {
	f := messagesObserveFixture(t)
	ai, canonical := messagesTypedChatAt(t, f, f.reader, "native-agent", "retained-session", "Closed review", "source-retained")
	f.run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := f.run.d.attachApplicationV3(f.run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	if err := f.run.d.refreshMessageParties(f.run.ctx); err != nil {
		t.Fatal(err)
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
	f.run.d.withdrawInSession(f.run.ctx, subject, session, "native-agent", ai)
	f.run.d.roles.Store(nil)
	page, err := messagesBaseListing(f.other, msg.InboxQuery{})
	if err != nil || page.Outcome != msg.OutcomePage {
		t.Fatal(page, err)
	}
	for _, row := range page.Inboxes {
		if row.Context == canonical {
			return
		}
	}
	t.Fatal("the closed chat left the listing while the roles were read again", page)
}

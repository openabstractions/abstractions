package agentconn

import (
	"crypto/rand"
	"strings"
	"testing"
)

// A woken turn's first read binds its chat only for a ticket this helper
// pointed to that chat and that is still unread. An unknown ticket, the
// ticket under another chat or another app, a ticket not yet in a pointer,
// and a ticket already read bind nothing.
func TestWakeTicketPendingNamesOnlyAnUnreadPointedTicketOfThatChat(t *testing.T) {
	_, ctx, _ := mainDiagnosticFixture(t)
	const app = "oa-claude-integration"
	// The book keys a ticket by the agent's own chat ID; the mailbox
	// context is the helper's.
	chat, other := "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	state, err := chatWakeReceiptWithRandom(ctx, app, "chat-"+strings.Repeat("3", 48), chat, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	reserved, err := state.Reserve(ctx, "0001")
	if err != nil {
		t.Fatal(err)
	}
	if wakeTicketPending(ctx, app, chat, reserved) {
		t.Fatal("a ticket in no pointer binds the chat")
	}
	if _, err := state.Pointer(ctx, reserved, ""); err != nil {
		t.Fatal(err)
	}
	if !wakeTicketPending(ctx, app, chat, reserved) {
		t.Fatal("the pointed ticket does not name its chat")
	}
	unknown := strings.Repeat("a", len(reserved))
	for _, c := range []struct{ app, chat, ticket string }{{app, chat, unknown}, {app, other, reserved}, {"oa-codex-integration", chat, reserved}, {app, chat, ""}} {
		if wakeTicketPending(ctx, c.app, c.chat, c.ticket) {
			t.Fatalf("%+v binds the chat", c)
		}
	}
	if _, ok, err := state.ConfirmChatWake(ctx, reserved); !ok || err != nil {
		t.Fatal("the ticket's chat could not read it", ok, err)
	}
	if wakeTicketPending(ctx, app, chat, reserved) {
		t.Fatal("a read ticket binds the chat again")
	}
}

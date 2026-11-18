//go:build windows

package main

import (
	"context"
	"strings"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// urgentMessageLife is how long the test's urgent messages stay current:
// an hour, far past any run of the test.
const urgentMessageLife = time.Hour

// TestUrgentSendInterruptsOnlyWhereItCan: the actual gateway sends an urgent
// note through the runtime to a busy chat of an app that declares stops_turn.
// Without the person's interrupt rule the message arrives once as an ordinary
// one and its sender reads why; with it the chat's inbox holds exactly one
// interrupt record, and a repeated InterruptTurn adds none.
func TestUrgentSendInterruptsOnlyWhereItCan(t *testing.T) {
	var sender rights.Subject
	rig := newChooseChatRigWith(t, "oa-codex-integration", func(_ *selfRegisteredRun, _ string, s rights.Subject) { sender = s }, "Busy")
	busy := rig.chats[0]
	stops := interruptStops
	interruptStops = func(ctx context.Context, d *applicationDirectory, application string) bool {
		return application == routingClaude || stops(ctx, d, application)
	}
	t.Cleanup(func() { interruptStops = stops })
	if got, err := rig.claude.TurnActivity(busy.instance, busy.context, msg.ChatActivityBusy); err != nil || got.Outcome != msg.OutcomePage {
		t.Fatal(got, err)
	}
	interrupts := func() int {
		t.Helper()
		page, err := rig.claude.Wait("", busy.context, msg.ViewHeaders, "", "", 0)
		if err != nil {
			t.Fatal(err)
		}
		found := 0
		for _, h := range page.Headers {
			if h.Event != nil && h.Event.Service == serviceEventMessages && h.Event.State == serviceEventStateInterrupt {
				found++
			}
		}
		return found
	}
	expires := time.Now().Add(urgentMessageLife).UnixMilli()
	send := func(key string) (map[string]any, string) {
		t.Helper()
		sent, text := rig.send(map[string]any{"to": "app:" + routingClaude, "context": busy.context, "kind": "note", "subject": key, "body": "urgent " + key, "idempotency_key": key, "expires_unix_ms": expires, "urgent": true})
		if sent["outcome"] != "sent" {
			t.Fatal("urgent send", sent, text)
		}
		return sent, text
	}

	_, text := send("urgent-without-rule")
	if !strings.Contains(text, "The message went as an ordinary one: The person has not allowed") || interrupts() != 0 {
		t.Fatalf("without the rule: %q, interrupts %d", text, interrupts())
	}
	if got := rig.inbox(busy); len(got) != 1 || got[0].Body != "urgent urgent-without-rule" {
		t.Fatal("the message did not arrive once", got)
	}

	policy := rig.run.f.a.rights.policy
	if err := policy.RegisterAction(grants.ApplicationMessageInterruptAction); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(sender, grants.ApplicationMessageInterruptAction, "app:"+routingClaude, true); err != nil {
		t.Fatal(err)
	}
	sent, text := send("urgent-with-rule")
	if !strings.Contains(text, "ends its running turn and reads this message next") || interrupts() != 1 {
		t.Fatalf("with the rule: %q, interrupts %d", text, interrupts())
	}
	// The same send again replays the accepted message, and the gateway
	// asks to interrupt for it a second time.
	replay, text := send("urgent-with-rule")
	if replay["message_id"] != sent["message_id"] || !strings.Contains(text, "ends its running turn") || interrupts() != 1 {
		t.Fatalf("a repeated interrupt: %v %q, interrupts %d", replay["message_id"], text, interrupts())
	}
	// The mark lives in the message's state file: a store opened afresh, as
	// after a runtime restart, writes no second record either.
	reopened, err := openMessageStore(rig.run.state, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	rig.apps.messages = reopened
	if _, text := send("urgent-with-rule"); !strings.Contains(text, "ends its running turn") || interrupts() != 1 {
		t.Fatalf("after a restart: %q, interrupts %d", text, interrupts())
	}
}

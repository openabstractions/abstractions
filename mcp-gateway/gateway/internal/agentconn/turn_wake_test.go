package agentconn

import (
	"context"
	"slices"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// W5 (AB-1s ruling 2026-11-09): a ticketed read calls TurnWake with the key
// the ticket reserved; a ticketless read whose pointer was never issued calls
// nothing; a ticketless read of an issued pointer stamps its key; a turn
// signal calls it with an empty key; anything else calls nothing.
func TestGatewayTurnWakeCalls(t *testing.T) {
	_, ctx, _ := mainDiagnosticFixture(t)
	hostChaosApplication(t, "oa-claude-integration", handoverFixtureHost{})
	binding := receiverTestBinding(t)
	chat := "chat-" + strings.Repeat("7", 48)
	state, err := hostWakeReceipt(ctx, "oa-claude-integration", chat, binding.thread)
	if err != nil {
		t.Fatal(err)
	}
	probe := &messagesProbe{page: wire.Page{Outcome: wire.OutcomePage}}
	b := &messagesBackend{application: "oa-claude-integration", instance: "owned", contextName: chat, native: func(context.Context) (nativeMessages, error) { return probe, nil }, wakeConfirm: state.ConfirmChatWake, wakeReserve: state.Reserve, wakePointer: state.Pointer, adapter: new(messagesAdapter)}
	key := strings.Repeat("ab", 16)
	if b.adapter.present(key) != "accepted" {
		t.Fatal("adapter key not registered")
	}
	read := func(ticket string) {
		t.Helper()
		if page, err := b.MessagesWait(ctx, gateway.MessagesWaitInput{WakeTicket: ticket}); err != nil || page.Outcome != wire.OutcomePage {
			t.Fatal(page, err)
		}
	}

	// A ticketless read with nothing held calls nothing.
	read("")
	if len(probe.turnWakes) != 0 {
		t.Fatal("an unwoken read stated a wake", probe.turnWakes)
	}

	// The adapter reserves through the watch tool and receives the pointer;
	// the reservation records the wake in the chat's record at once.
	probe.page = wire.Page{Outcome: wire.OutcomePage, Wake: "0001"}
	watched, err := b.MessagesWatch(ctx, gateway.MessagesWatchInput{AdapterKey: key, ReserveWake: "0001"})
	if err != nil || watched.WakeTicket == "" || watched.WakePointer == "" {
		t.Fatal(watched, err)
	}
	if !slices.Equal(probe.turnWakes, []string{"0001"}) {
		t.Fatal("the reservation did not record its wake", probe.turnWakes)
	}
	probe.page = wire.Page{Outcome: wire.OutcomePage}
	read(watched.WakeTicket)
	if !slices.Equal(probe.turnWakes, []string{"0001", "0001"}) || probe.contextName != chat || probe.instance != "owned" {
		t.Fatal("ticketed read did not state its reserved key", probe.turnWakes, probe.instance, probe.contextName)
	}
	// Reading again in the same turn keeps the chain: nothing more is called.
	read("")
	read(watched.WakeTicket)
	if len(probe.turnWakes) != 2 {
		t.Fatal("a later read in the woken turn changed its chain", probe.turnWakes)
	}

	// A reservation whose pointer was never issued sets nothing.
	if ticket, err := state.Reserve(ctx, "0002"); err != nil || ticket == "" {
		t.Fatal(ticket, err)
	}
	read("")
	if len(probe.turnWakes) != 2 {
		t.Fatal("an unissued pointer stated a wake", probe.turnWakes)
	}
	if ticket, err := state.Reserve(ctx, "0003"); err != nil || ticket == "" {
		t.Fatal(ticket, err)
	} else if _, err := state.Pointer(ctx, ticket, "Claude"); err != nil {
		t.Fatal(err)
	}
	// A ticketless read of an issued pointer is the woken turn's read.
	read("")
	if !slices.Equal(probe.turnWakes, []string{"0001", "0001", "0003"}) {
		t.Fatal("ticketless read of an issued pointer", probe.turnWakes)
	}

	// Turn signals end the chain with an empty key; a bad one calls nothing.
	for _, turn := range []string{"ended", "person"} {
		if out, err := b.MessagesWatch(ctx, gateway.MessagesWatchInput{AdapterKey: key, Turn: turn}); err != nil || out.Outcome.String() != "page" {
			t.Fatal(turn, out, err)
		}
	}
	if out, err := b.MessagesWatch(ctx, gateway.MessagesWatchInput{AdapterKey: key, Turn: "maybe"}); err != nil || out.Outcome.String() != "invalid" {
		t.Fatal(out, err)
	}
	if !slices.Equal(probe.turnWakes, []string{"0001", "0001", "0003", "", ""}) {
		t.Fatal("turn signals", probe.turnWakes)
	}
	want := []string{"wake:0001", "wake:0001", "wake:0003", "wake:", "wake:", "person:owned:" + chat}
	if !slices.Equal(probe.turnSignals, want) {
		t.Fatal("person turn did not follow the keyed empty TurnWake", probe.turnSignals)
	}
	for _, wrongKey := range []string{"", strings.Repeat("cd", 16)} {
		if out, err := b.MessagesWatch(ctx, gateway.MessagesWatchInput{AdapterKey: wrongKey, Turn: "person"}); err != nil || out.Reason != "adapter_key" {
			t.Fatal("unkeyed or foreign-key signal", out, err)
		}
	}
	if !slices.Equal(probe.turnSignals, want) {
		t.Fatal("a refused signal reached the native endpoint", probe.turnSignals)
	}
	probe.personTurnErr = &wire.ServiceError{Code: wire.ServiceErrorCodeUnknownMethod}
	if out, err := b.MessagesWatch(ctx, gateway.MessagesWatchInput{AdapterKey: key, Turn: "person"}); err != nil || out.Outcome != wire.OutcomePage {
		t.Fatal("older runtime lost its watch", out, err)
	}
	want = append(want, "wake:", "person:owned:"+chat)
	b.application = "oa-opencode-integration"
	if out, err := b.MessagesWatch(ctx, gateway.MessagesWatchInput{AdapterKey: key, Turn: "person"}); err != nil || out.Outcome != wire.OutcomePage {
		t.Fatal("OpenCode watch", out, err)
	}
	want = append(want, "wake:")
	if !slices.Equal(probe.turnSignals, want) {
		t.Fatal("OpenCode could reset a reply-loop count", probe.turnSignals)
	}
}

package agentconn

import (
	"reflect"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// Architect rulings 2026-11-12 and P3 2026-11-22 (messages CONTRACT,
// "Program-only routing and chat disclosure"): the gateway words the runtime's program-only outcomes and
// names the chat a prepared request reaches.
func TestMessagesPrepareProgramOnlyOutcomes(t *testing.T) {
	b, p := reply1884Fixture()

	p.prepareResult = wire.PrepareResult{Outcome: wire.OutcomeUnavailable, Reason: "no_reachable_chat"}
	out, err := b.MessagesPrepare(t.Context(), gateway.MessagesPrepareInput{Receiver: "Claude", Body: "body"})
	if err != nil || out.Outcome != "no_reachable_chat" || !strings.Contains(out.Guidance, "knows no Claude chat") || !strings.Contains(out.Guidance, "nothing was sent") || len(out.Choices) != 0 || out.SendArguments != nil {
		t.Fatal("no_reachable_chat", out, err)
	}

	choices := []wire.Inbox{
		{Program: "app:oa-claude-integration", Context: "internal-one", ChatTitle: "Pictures", Revision: "r1", LastSeenUnixMs: 2000, Reach: new(wire.InboxReachOpen), Hints: []string{"last_exchanged"}},
		{Program: "app:oa-claude-integration", Context: "internal-two", ChatTitle: "Reports", Revision: "r2", LastSeenUnixMs: 1000, Reach: new(wire.InboxReachOpen)},
	}
	p.prepareResult = wire.PrepareResult{Outcome: wire.OutcomeConflict, Reason: "ambiguous_receiver", Choices: choices}
	out, err = b.MessagesPrepare(t.Context(), gateway.MessagesPrepareInput{Receiver: "Claude", Body: "body"})
	if err != nil || out.Outcome != "ambiguous_receiver" || len(out.Choices) != 2 ||
		!strings.HasPrefix(out.Guidance, "Several Claude chats can receive: ") ||
		!strings.Contains(out.Guidance, "then call oa_messages_send with the same receiver and body plus that choice's context.") ||
		!strings.Contains(out.Guidance, `"Pictures" (last_exchanged)`) || !strings.Contains(out.Guidance, `"Reports". Nothing was sent.`) || !strings.Contains(out.Guidance, "Nothing was sent.") || strings.Contains(out.Guidance, "internal-one") ||
		!reflect.DeepEqual(out.Choices[0].Hints, []string{"last_exchanged"}) || out.Choices[1].Hints != nil {
		t.Fatal("ambiguous program-only send", out, err)
	}

	prepared := wire.SendRequest{To: "app:oa-claude-integration", Context: "internal-one", Kind: wire.KindQuestion, Body: "body", IdempotencyKey: "native-key", ExpiresUnixMs: 987654321000, AnswerByUnixMs: 987654320000}
	p.prepareResult = wire.PrepareResult{Outcome: wire.OutcomePage, SendRequest: &prepared, ChatTitle: "Pictures"}
	out, err = b.MessagesPrepare(t.Context(), gateway.MessagesPrepareInput{Receiver: "Claude", Body: "body"})
	if err != nil || out.Outcome != "prepared" || out.ChatTitle != "Pictures" || out.Context != "internal-one" || out.SendArguments == nil || out.SendArguments.Context != "internal-one" {
		t.Fatal("prepared result does not name its chat", out, err)
	}
}

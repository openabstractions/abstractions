package gateway

import (
	"context"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MessagesInterruptBackend ends the running turn of the chat that receives a
// message this chat sent, where the person allowed it.
type MessagesInterruptBackend interface {
	MessagesInterruptTurn(ctx context.Context, messageID string) (wire.StopResult, error)
}

// sendUrgentContent is sendResultContent for a send whose urgent argument
// asks the receiving chat to end its running turn. The message is sent as an
// ordinary one first; the interrupt is a second call on the accepted message.
func sendUrgentContent(ctx context.Context, b MessagesBackend, names AgentNames, out wire.SendResult, args MessagesSendInput) *mcp.CallToolResult {
	r := sendResultContent(names, out, args)
	if !args.Urgent || args.Withdraw != "" || out.Outcome != wire.OutcomeSent || out.MessageID == "" {
		return r
	}
	stop := wire.StopResult{Outcome: wire.OutcomeUnavailable, Reason: "older_runtime"}
	if stopper, ok := b.(MessagesInterruptBackend); ok {
		var err error
		if stop, err = stopper.MessagesInterruptTurn(ctx, out.MessageID); err != nil {
			stop = wire.StopResult{Outcome: wire.OutcomeUnknown}
		}
	}
	title := AgentTitleText(names, args.To)
	r.Content = append(r.Content, assistantText(urgentText(title, stop)))
	return r
}

// urgentText says in plain words what became of the request to end the
// receiving chat's turn.
func urgentText(title string, stop wire.StopResult) string {
	if stop.Outcome == wire.OutcomePage {
		return title + " ends its running turn and reads this message next."
	}
	why := "OpenAbstractions could not ask it to stop."
	switch stop.Reason {
	case "urgent_not_allowed":
		why = "The person has not allowed this app to stop " + title + "'s running turn."
	case "not_busy":
		why = "The chat is not running a turn."
	case "read":
		why = "The chat already read it."
	case "held":
		why = "It waits for the person's permission."
	case "no_stop":
		why = title + " has no way to stop a running turn."
	case "paired_computer":
		why = "The chat is on a paired computer."
	case "older_runtime":
		why = "This computer's OpenAbstractions is older and cannot stop a turn."
	}
	return "The message went as an ordinary one: " + why
}

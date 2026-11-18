package agentconn

import (
	"context"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// actionWakeResponder is the service's action approval view of one chat.
type actionWakeResponder struct {
	approvals []asks.AnswerableActionApproval
}

func (r *actionWakeResponder) ListActionApprovals(string, string, int64) (asks.AnswerableActionApprovalPage, error) {
	return asks.AnswerableActionApprovalPage{Outcome: asks.OperatorPageOutcomePage, Approvals: r.approvals, Complete: true}, nil
}

func (r *actionWakeResponder) AnswerActionApproval(string, string, string) (asks.ChoiceDecision, error) {
	return asks.ChoiceDecision{}, nil
}

type approvalWakeFixture struct {
	b         *messagesBackend
	responder *actionWakeResponder
	probe     *messagesProbe
}

func newApprovalWakeFixture(t *testing.T) approvalWakeFixture {
	t.Helper()
	responder := &actionWakeResponder{}
	probe := &messagesProbe{page: wire.Page{Outcome: wire.OutcomePage, Revision: "r1"}}
	adapter := new(messagesAdapter)
	adapter.present(strings.Repeat("ab", 16))
	b := &messagesBackend{application: "oa-claude-integration", instance: "owned", contextName: "chat-" + strings.Repeat("8", 48),
		native: func(context.Context) (nativeMessages, error) { return probe, nil }, adapter: adapter,
		replyOnly:  new(gateway.ReplyOnlyTurn),
		asksAccess: func(context.Context) (string, error) { return "not_granted", nil },
		responder:  func(context.Context) (gateway.AsksResponder, error) { return responder, nil }}
	return approvalWakeFixture{b: b, responder: responder, probe: probe}
}

func (f approvalWakeFixture) watch(t *testing.T) gateway.MessagesWatchResult {
	t.Helper()
	out, err := f.b.MessagesWatch(t.Context(), gateway.MessagesWatchInput{})
	if err != nil || out.Outcome != wire.OutcomePage {
		t.Fatal(out, err)
	}
	return out
}

func (f approvalWakeFixture) reserve(t *testing.T, id string) gateway.MessagesWatchResult {
	t.Helper()
	out, err := f.b.MessagesWatch(t.Context(), gateway.MessagesWatchInput{ReserveApproval: id, AdapterKey: strings.Repeat("ab", 16)})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestApprovalWakesTheToldChatOnceEvenWhenItReturns(t *testing.T) {
	f := newApprovalWakeFixture(t)
	f.responder.approvals = []asks.AnswerableActionApproval{{ID: "listed-only"}}
	if out := f.watch(t); out.ApprovalWake != "" {
		t.Fatal("an approval this chat is not told of woke it", out.WatchMetadata)
	}
	f.responder.approvals = append(f.responder.approvals, asks.AnswerableActionApproval{ID: "told", Wake: true})
	if out := f.watch(t); out.ApprovalWake != "told" || out.ActionApprovals == nil || *out.ActionApprovals != 1 {
		t.Fatal("the told chat did not wake", out.WatchMetadata)
	}
	if out := f.reserve(t, "told"); out.Outcome != wire.OutcomePage || len(f.probe.turnWakes) != 1 || f.probe.turnWakes[0] != "approval:told" {
		t.Fatal("reservation", out, f.probe.turnWakes)
	}
	f.responder.approvals = nil
	f.watch(t)
	f.responder.approvals = []asks.AnswerableActionApproval{{ID: "told", Wake: true}}
	if out := f.watch(t); out.ApprovalWake != "" {
		t.Fatal("an approval that left the list and returned woke the chat again", out.WatchMetadata)
	}
	if out := f.reserve(t, "told"); out.Outcome == wire.OutcomePage {
		t.Fatal("the same approval was reserved twice")
	}
	// A re-ask after expiry has a new ID and wakes the chat once.
	f.responder.approvals = []asks.AnswerableActionApproval{{ID: "told-2", Wake: true}}
	if out := f.watch(t); out.ApprovalWake != "told-2" {
		t.Fatal("the successor did not wake", out.WatchMetadata)
	}
	f.reserve(t, "told-2")
	if out := f.watch(t); out.ApprovalWake != "" {
		t.Fatal("the successor woke twice", out.WatchMetadata)
	}
}

func TestNoApprovalWakeWhileAReplyOnlyMarkLives(t *testing.T) {
	f := newApprovalWakeFixture(t)
	f.responder.approvals = []asks.AnswerableActionApproval{{ID: "told", Wake: true}}
	f.b.replyOnly.Begin([]string{"opencode"})
	if out := f.watch(t); out.ApprovalWake != "" {
		t.Fatal("a turn another agent started got an approval wake", out.WatchMetadata)
	}
	if out := f.reserve(t, "told"); out.Outcome == wire.OutcomePage || len(f.probe.turnWakes) != 0 {
		t.Fatal("a reply-only turn reserved an approval wake")
	}
	f.b.replyOnly.End("")
	if out := f.watch(t); out.ApprovalWake != "told" {
		t.Fatal("the wake did not come after the mark ended", out.WatchMetadata)
	}
}

// The gateway itself holds an approval turn to the two approval tools, so a
// missing or wrong hook changes nothing; the turn's end frees the chat.
func TestApprovalTurnAllowsOnlyTheApprovalTools(t *testing.T) {
	f := newApprovalWakeFixture(t)
	f.responder.approvals = []asks.AnswerableActionApproval{{ID: "told", Wake: true}}
	f.watch(t)
	if out := f.reserve(t, "told"); out.Outcome != wire.OutcomePage {
		t.Fatal("reservation", out)
	}
	for _, name := range gateway.ActionApprovalToolNames() {
		if reason := f.b.ReplyOnlyRefusal(t.Context(), name, nil); reason != "" {
			t.Fatal("an approval tool was refused in its turn", name, reason)
		}
	}
	for _, name := range []string{gateway.ToolToolsCall, gateway.ToolMessagesSend, "oa_messages_reply", "oa_asks_answer"} {
		if reason := f.b.ReplyOnlyRefusal(t.Context(), name, nil); reason != approvalTurnRefusal {
			t.Fatal("another tool ran in an approval turn", name, reason)
		}
	}
	f.b.turnWake(f.probe, "")
	if reason := f.b.ReplyOnlyRefusal(t.Context(), gateway.ToolToolsCall, nil); reason != "" {
		t.Fatal("the approval turn outlived its end", reason)
	}
}

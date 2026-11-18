package agentconn

import (
	"context"
	"sync"

	asks "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// approvalWakePrefix marks the TurnWake key of a turn OpenAbstractions
// started for one action approval.
const approvalWakePrefix = "approval:"

// approvalWokenLimit bounds the approvals one connection remembers waking
// its chat for; the oldest is forgotten first.
const approvalWokenLimit = 256

// approvalWakes are the approvals this connection woke its chat for. A
// complete list never clears them: an approval that leaves the list and
// returns wakes the chat no second time.
type approvalWakes struct {
	mu    sync.Mutex
	order []string
	woken map[string]bool
}

func (w *approvalWakes) has(id string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.woken[id]
}

func (w *approvalWakes) add(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.woken == nil {
		w.woken = map[string]bool{}
	}
	if w.woken[id] {
		return
	}
	if len(w.order) >= approvalWokenLimit {
		delete(w.woken, w.order[0])
		w.order = w.order[1:]
	}
	w.order = append(w.order, id)
	w.woken[id] = true
}

// readApprovalWake adds the approval this chat is told of and was not woken
// for yet. A turn another agent's message started gets none.
func (b *messagesBackend) readApprovalWake(ctx context.Context, out *gateway.WatchMetadata) {
	chat := b.AsksChat()
	if chat == "" || b.replyOnly != nil && b.replyOnly.Active() {
		return
	}
	responder, err := b.AsksResponder(ctx)
	if err != nil {
		return
	}
	actions, ok := responder.(gateway.AsksActionResponder)
	if !ok {
		return
	}
	page, err := actions.ListActionApprovals(chat, "", 64)
	if err != nil || page.Outcome != asks.OperatorPageOutcomePage {
		return
	}
	told := int64(0)
	for _, a := range page.Approvals {
		if !a.Wake {
			continue
		}
		told++
		if out.ApprovalWake == "" && !b.approvalWakes.has(a.ID) {
			out.ApprovalWake = a.ID
		}
	}
	out.ActionApprovals = &told
}

// reserveApprovalWake records that the adapter starts a turn for one
// approval: the chat is not woken for it again, and the runtime records the
// turn as OpenAbstractions' own.
func (b *messagesBackend) reserveApprovalWake(ctx context.Context, in gateway.MessagesWatchInput) (gateway.MessagesWatchResult, error) {
	refused := gateway.MessagesWatchResult{}
	refused.Outcome = wire.OutcomeUnavailable
	// Only the host adapter, by its registered key, starts such a turn.
	if !b.adapter.admits(in.AdapterKey, true) || b.replyOnly != nil && b.replyOnly.Active() || b.approvalWakes.has(in.ReserveApproval) {
		return refused, nil
	}
	var probe gateway.WatchMetadata
	b.readApprovalWake(ctx, &probe)
	if probe.ApprovalWake != in.ReserveApproval {
		return refused, nil
	}
	// The turn starts in the chat a host's start bound, the chat that
	// answers.
	owner := b
	if receiver, ok := b.chatBodyBackend(ctx); ok && receiver != nil {
		owner = receiver
	}
	c, err := owner.native(ctx)
	if err != nil {
		return refused, nil
	}
	b.approvalWakes.add(in.ReserveApproval)
	if !owner.turnWake(c, approvalWakePrefix+in.ReserveApproval) {
		return refused, nil
	}
	out := gateway.MessagesWatchResult{}
	out.Outcome = wire.OutcomePage
	out.Context = b.AsksChat()
	out.ApprovalWake = in.ReserveApproval
	return out, nil
}

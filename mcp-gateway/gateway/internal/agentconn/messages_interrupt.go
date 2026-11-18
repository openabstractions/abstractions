package agentconn

import (
	"context"
	"errors"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// MessagesInterruptTurn asks the runtime to end the running turn of the chat
// that receives messageID, a message this inbox sent. A runtime that does not
// know the call answers unavailable with reason older_runtime.
func (b *messagesBackend) MessagesInterruptTurn(ctx context.Context, messageID string) (wire.StopResult, error) {
	ctx, cancel, ok := messagesEffectContext(ctx)
	defer cancel()
	if !ok {
		return wire.StopResult{Outcome: wire.OutcomeUnavailable}, nil
	}
	c, err := b.native(ctx)
	if err != nil {
		return wire.StopResult{Outcome: wire.OutcomeUnavailable}, nil
	}
	stopper, ok := c.(interface {
		InterruptTurn(instance, sourceContext, messageID string) (wire.StopResult, error)
	})
	if !ok {
		return wire.StopResult{Outcome: wire.OutcomeUnavailable, Reason: "older_runtime"}, nil
	}
	out, err := stopper.InterruptTurn(b.inboxInstance(), b.contextName, messageID)
	if err != nil {
		var service *wire.ServiceError
		var dispatch wire.DispatchError
		if errors.As(err, &service) && service.Code == wire.ServiceErrorCodeUnknownMethod ||
			errors.As(err, &dispatch) && dispatch == "unknown_method" {
			return wire.StopResult{Outcome: wire.OutcomeUnavailable, Reason: "older_runtime"}, nil
		}
		return wire.StopResult{Outcome: wire.OutcomeUnknown, Reason: messageReplyCause("InterruptTurn", err)}, nil
	}
	return out, nil
}

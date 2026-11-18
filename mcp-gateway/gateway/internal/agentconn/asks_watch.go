package agentconn

import (
	"context"
	"fmt"

	waitwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/responderwait"
	asksclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/client"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

func (b *messagesBackend) AsksWatch(ctx context.Context, in gateway.AsksWatchInput) (gateway.AsksWatchResult, error) {
	if in.WaitMs != 0 || len(in.Revision) > 128 {
		return gateway.AsksWatchResult{Outcome: "invalid", Items: []gateway.AsksWatchItem{}}, nil
	}
	responder, err := b.AsksResponder(ctx)
	if err != nil {
		return gateway.AsksWatchResult{Outcome: "unavailable", Items: []gateway.AsksWatchItem{}}, nil
	}
	return gateway.ObserveAsks(ctx, in, responder, b.asksAccess)
}

// asksWatchAccess reads whether this connection's answerer is enrolled. The
// runtime binds the answerer, for a connector its proven launcher
// (RULING-2026-11-28-asks-answering-over-mcp), and its responder wait list
// answers page for an enrolled answerer and forbidden for any other.
func asksWatchAccess(machine *client.Machine) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		binding, err := machine.ResolveService(ctx, client.AsksResponderWaitContract, client.Requirements{Scope: client.ScopeLocal})
		if err != nil {
			return "", err
		}
		page, err := asksclient.NewResponderWaitWithTransport(binding.Transport()).ListWaitingContext(ctx, "", 1)
		if err != nil {
			return "", err
		}
		switch page.Outcome {
		case waitwire.OutcomePage:
			return rights.DecisionOutcomePermitted.String(), nil
		case waitwire.OutcomeForbidden:
			return rights.DecisionOutcomeNotGranted.String(), nil
		}
		return "", fmt.Errorf("asks: enrollment unread: %v", page.Outcome)
	}
}

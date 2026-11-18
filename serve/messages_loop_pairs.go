package main

import (
	"context"
	"errors"

	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

type messageLoopPairIdentity struct {
	ID, FirstApplication, SecondApplication string
}

// messageLoopPairs reads the current enrolled program identities and the
// permissions that join them. One Rights revision covers the entire result.
// Uncertain registration or policy state cannot be displayed as Working.
func (h *applicationsHost) messageLoopPairs(ctx context.Context) ([]messageLoopPairIdentity, error) {
	d := h.directory
	facts, err := d.currentMessagingFacts(ctx)
	if err != nil {
		return nil, err
	}
	if facts.owner != d.owner || h.messageRights == nil {
		return nil, errors.New("messages: reply loop permissions unavailable")
	}
	if err := facts.current(ctx); err != nil {
		return nil, err
	}
	pairs := []messageLoopPairIdentity{}
	seen := map[string]bool{}
	revision := ""
	for i, first := range facts.agents {
		for _, second := range facts.agents[i:] {
			id := messageLoopPairKey(first.program, second.program)
			if seen[id] {
				continue
			}
			permitted, err := h.messageLoopPairPermitted(ctx, first, second, &revision)
			if err != nil {
				return nil, err
			}
			if permitted {
				seen[id] = true
				pairs = append(pairs, messageLoopPairIdentity{id, first.name, second.name})
			}
		}
	}
	if err := facts.current(ctx); err != nil {
		return nil, err
	}
	return pairs, nil
}

func (h *applicationsHost) messageLoopPairPermitted(ctx context.Context, first, second messagePartyAgent, revision *string) (bool, error) {
	check := func(source, target messagePartyAgent) (bool, error) {
		decision := h.messageRights.decide(ctx, rights.Subject{Account: h.directory.owner, Program: source.program}, ActionApplicationMessage, "app:"+target.name)
		if decision.PolicyRevision == "" || *revision != "" && decision.PolicyRevision != *revision {
			return false, errors.New("messages: reply loop permissions changed")
		}
		*revision = decision.PolicyRevision
		return messagePartyPermit(decision.Outcome)
	}
	forward, err := check(first, second)
	if err != nil || first == second {
		return forward, err
	}
	reverse, err := check(second, first)
	return forward || reverse, err
}

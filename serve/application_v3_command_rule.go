package main

import (
	"context"
	"errors"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func (g *applicationV3Gateway) commandRule(ctx context.Context, c applicationV3Caller, k *applicationV3Kept, class appmodel.CommandClass, command string) rights.DecisionOutcome {
	action := "abstraction.facade/command." + class.String()
	legacy := g.policy.decide(ctx, c.subject, action, "app:"+k.manifest.Name)
	if legacy.Outcome != rights.DecisionOutcomePermitted && legacy.Outcome != rights.DecisionOutcomeNotGranted {
		return legacy.Outcome
	}
	p := g.policy.policy
	selection, err := grants.AppCommandSelection(action, grants.AppCommandTarget{App: k.manifest.Name, Command: command})
	if err != nil {
		return rights.DecisionOutcomeUnavailable
	}
	if _, ok := p.Definitions.SelectorDefinition(selection.Permission); !ok {
		return rights.DecisionOutcomeNotGranted
	}
	// Both rules must come from the same decision revision. A class Block
	// hides an exact Allow, and an exact Block also limits a class Allow.
	if legacy.PolicyRevision == "" {
		return rights.DecisionOutcomeUnavailable
	}
	ctx, _ = g.policy.bindCaller(ctx, c.subject)
	checked := p.CheckExplicitPermissionEffectContext(ctx, rights.PermissionEffect{Subject: c.subject, Selections: []rights.PermissionSelection{selection}}, legacy.PolicyRevision)
	if checked.Outcome != rights.BatchCheckOutcomeChecked || len(checked.Outcomes) != 1 {
		return rights.DecisionOutcomeUnavailable
	}
	return checked.Outcomes[0]
}

func (g *applicationV3Gateway) exactCommandAuthorization(ctx context.Context, c applicationV3Caller, k *applicationV3Kept, v applicationV3Invocation, command string) (applicationV3ConsentResult, bool) {
	high := v.class == appmodel.CommandClassDestroy || v.class == appmodel.CommandClassSend
	check := func(ctx context.Context) rights.DecisionOutcome {
		if !c.valid(g.directory.owner) || k.recheck(ctx) != nil {
			return rights.DecisionOutcomeUnavailable
		}
		outcome := g.commandRule(ctx, c, k, v.class, command)
		if outcome == rights.DecisionOutcomePermitted && high {
			agent, err := g.agentSubject(ctx, c)
			if err != nil || !agent {
				// The shared gateway always takes the person-only question.
				return rights.DecisionOutcomeNotGranted
			}
		}
		return outcome
	}
	switch check(ctx) {
	case rights.DecisionOutcomeNotGranted:
		return applicationV3ConsentResult{}, false
	case rights.DecisionOutcomeDenied:
		return applicationV3ConsentResult{outcome: "not_permitted", reason: "rights"}, true
	case rights.DecisionOutcomePermitted:
		return applicationV3ConsentResult{exactHighRisk: high, recheck: func(ctx context.Context) error {
			if check(ctx) != rights.DecisionOutcomePermitted {
				return errors.New("application command: permission changed")
			}
			return ctx.Err()
		}}, true
	default:
		return applicationV3ConsentResult{outcome: "unavailable", reason: "rights"}, true
	}
}

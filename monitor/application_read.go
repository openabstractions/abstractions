package main

import (
	"context"
	"errors"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

const (
	// applicationReadAction is the Applications service's Observe permission.
	applicationReadAction = "abstraction.facade/application.read"
	// applicationActivateAction is its Activate permission, which the Apps
	// page's Open uses.
	applicationActivateAction = "abstraction.facade/application.activate"
)

// applicationResource is the rights resource of one registered name.
func applicationResource(name string) string { return "app:" + name }

// applicationReadOperator is the rights operator surface the rule needs.
type applicationReadOperator interface {
	ListPolicyContext(ctx context.Context, cursor string, limit int64) (rightsclient.PolicyPage, error)
	SetRulesForContext(ctx context.Context, expected string, rules []rightsclient.PolicyRule, ttl time.Duration, why string) (rightsclient.PolicyEdit, error)
}

// panelApplicationReads writes through the runtime's rights operator for the
// subject the runtime observes on the Panel's own connection, the subject the
// Applications service decides Observe for.
type panelApplicationReads struct{}

func (panelApplicationReads) resolve(ctx context.Context) (applicationReadOperator, rightsclient.Subject, error) {
	machine := panelMachine()
	caller, err := machine.ObserveCaller(ctx)
	if err != nil {
		return nil, rightsclient.Subject{}, err
	}
	if caller.Outcome != fwire.CallerOutcomeObserved || caller.Account == "" || caller.Program == "" {
		return nil, rightsclient.Subject{}, errors.New("the runtime did not name the Panel's own account and program")
	}
	operator, err := machine.ResolveRightsOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, rightsclient.Subject{}, err
	}
	return operator, rightsclient.Subject{Account: caller.Account, Program: caller.Program}, nil
}

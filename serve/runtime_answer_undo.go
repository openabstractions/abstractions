package main

import (
	"context"
	"errors"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsservice "github.com/openabstractions/abstraction-rights/go/authorization"
)

var _ rightsservice.AnswerUndoChanges = (*rightsChanges)(nil)

// AdmitAnswerUndo is rightsservice.AnswerUndoChanges.AdmitAnswerUndo. The
// Asks presenter may take back one agent's lasting Allow: the occurrence its
// started presentation claim holds, answered by a responder. Every other
// question, answer and caller is refused.
func (c *rightsChanges) AdmitAnswerUndo(ctx context.Context, peer *identity.Peer, _ rwire.Subject, questionID string) error {
	if peer == nil || c.r.engineCheck || c.asks == nil || c.asks.book == nil || !c.r.isPresenterPeer(ctx, peer) {
		return rightsservice.ErrOperatorForbidden
	}
	if !c.asks.book.AnsweredUndoHeld(questionID) {
		return rightsservice.ErrOperatorForbidden
	}
	return nil
}

// PrepareAnswerUndo is rightsservice.AnswerUndoChanges.PrepareAnswerUndo.
// It reads the person's own No for that agent on each exact target the
// answer covered, so the next request for the same thing asks the person,
// and writes nothing: the Undo saves the No and removes the agent's Allow
// in one conditional edit. Any failure refuses the Undo, and the Allow
// stays.
func (c *rightsChanges) PrepareAnswerUndo(ctx context.Context, _ rwire.Subject, questionID string) (rights.AnswerUndoNo, error) {
	if c.asks == nil || c.asks.book == nil {
		return rights.AnswerUndoNo{}, errors.New("asks: no Book")
	}
	record, ok := c.asks.book.Get(questionID)
	if !ok || record.AnsweredBy != asks.AnsweredByResponder || record.Answerer == "" {
		return rights.AnswerUndoNo{}, errors.New("asks: the question is no agent's answer")
	}
	person, ok := c.r.setterPanel(ctx)
	if !ok || person == "" {
		return rights.AnswerUndoNo{}, errors.New("rights: no Panel is known to set the person's No")
	}
	targets, err := answerUndoTargets(record)
	if err != nil {
		return rights.AnswerUndoNo{}, err
	}
	agent := rwire.Subject{Account: c.r.owner, Program: record.Answerer}
	no := rights.AnswerUndoNo{By: rwire.Subject{Account: c.r.owner, Program: person}}
	for _, resource := range targets {
		no.Rules = append(no.Rules, rwire.PolicyRule{Subject: agent, Action: asks.AnswerAction, Resource: resource, Permit: false})
	}
	return no, nil
}

// answerUndoTargets names the exact first-use answer scopes an agent's
// Allow covered: one per target program, action and resource.
func answerUndoTargets(record asks.Record) ([]string, error) {
	type target struct{ program, action, resource string }
	var targets []target
	switch {
	case record.TypedPermission != nil:
		rules, _, ok := grants.ApplicationPermissionRules(record.TypedPermission.Effect)
		if !ok {
			return nil, errors.New("asks: the permission names no application targets")
		}
		for _, r := range rules {
			targets = append(targets, target{r.Subject.Program, r.Action, r.Resource})
		}
	case record.Permission != nil:
		for _, t := range record.Permission.Targets {
			targets = append(targets, target{t.Program, t.Action, t.Resource})
		}
	}
	if len(targets) == 0 {
		return nil, errors.New("asks: the answer names no target")
	}
	names := make([]string, 0, len(targets))
	for _, t := range targets {
		name, err := asks.FirstUseAnswerResource(t.program, t.action, t.resource, "allow")
		if err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, nil
}

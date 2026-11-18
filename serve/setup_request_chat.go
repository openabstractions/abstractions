package main

import (
	"context"
	"errors"

	asks "github.com/openabstractions/abstraction-asks/go"
	inference "github.com/openabstractions/abstraction-inference/go"
	rightspolicy "github.com/openabstractions/abstraction-rights/go"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// The requesting app's chat permission after RequestSetup (ruling
// 2026-12-05 batch 2, item 6). An app that declares the chat need and asks
// for use code names itself in Setup's question, which adds "<App> can use
// this model." When the presenter reports the completed step and the Book
// holds the person's Set up answer, the runtime writes one rule for the
// subject it verified at the request: inference.complete on the local chat
// host, with reason setup. Not now writes nothing. A rule the person already
// holds for that target stays as set. The Panel's Activity lists the rule
// with Undo.

// setupChatWhy is the reason the rights service records for the rule; the
// Panel's Activity lists Setup's permissions by it.
const setupChatWhy = "setup"

// setupChatRule is the one rule the permission writes for subject.
func setupChatRule(subject rights.Subject) rights.PolicyRule {
	return rights.PolicyRule{Subject: subject, Action: inference.ActionComplete, Resource: inference.ResourceHost(product.ModelHost), Permit: true}
}

// grantSetupRequesterChat writes the requester's chat permission for the
// answered occurrence r: only for a code request the person answered Set up
// through the operator, and only for the subject retained with the request.
func (d *applicationDirectory) grantSetupRequesterChat(ctx context.Context, r asks.Record, requester *setupRequester, authorize func() error) error {
	if requester == nil || r.Content == nil || r.Option != "setup" || r.AnsweredBy != asks.AnsweredByOperator {
		return nil
	}
	facts, err := asks.SetupFactsFromSlots(r.Content.Slots)
	if err != nil {
		return err
	}
	if facts.RequestUse != "code" || facts.Requester == "" {
		return nil
	}
	if d.setupChatGrant == nil {
		return errors.New("setup: the chat permission's rights are unavailable")
	}
	return d.setupChatGrant(ctx, rights.Subject{Account: requester.Account, Program: requester.Program}, authorize)
}

// grantSetupChat writes the setup chat rule for subject of this runtime's
// account, set by the runtime with setupChatWhy, where the target holds no
// rule yet.
func (r *runtimeRights) grantSetupChat(ctx context.Context, subject rights.Subject, authorize func() error) error {
	if r == nil || r.policy == nil || len(r.operators) == 0 {
		return errors.New("setup: rights unavailable")
	}
	if subject.Account != r.owner || subject.Program == "" {
		return errors.New("setup: the requester is outside this runtime's account")
	}
	_, err := r.policy.EnsureRules(ctx, []rights.PolicyRule{setupChatRule(subject)}, rightspolicy.RuleEdit{By: r.self(), Why: setupChatWhy}, authorize)
	return err
}

//go:build windows

package main

import (
	"context"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A start permit OA carried from a 0.9.0 codex-v1 permit wakes a closed chat
// with the host's tools unlimited and asks nothing, while OA's own tools in
// the turn stay reply-only. Once the person answers the permit again, wake
// follows the full-tools rule: off without it, on with it.
func TestUpgradeCarriesCodexChatSettingsWake(t *testing.T) {
	app, panel := exampleHostUnlimitedDocuments(t)
	f := newExampleWakeFlowOf(t, "", app, panel)
	f.run.d.panelProof = func(context.Context, string) bool { return true }
	r := f.policy
	sender := rwire.Subject{Account: f.actor.Account, Program: f.actor.Program}
	current := messageStartResource(exampleIntegrationApp)
	earlier := messageStartResourceWorded("receiver-090", "earlier")
	if err := r.policy.Set(sender, grants.ApplicationMessageStartAction, earlier, true); err != nil {
		t.Fatal(err)
	}
	carry := []rights.RuleCarry{{Subject: sender, Action: grants.ApplicationMessageStartAction, To: current, Permits: []string{earlier}, Label: keptWakeLabelFor(f.program)}}
	r.kept()
	if n, err := r.policy.CarryRules(f.run.ctx, carry, rights.RuleEdit{By: r.self(), Why: startTranslationWhy}, func() error { return nil }); err != nil || len(n) != 1 {
		t.Fatalf("carry: %v %v", n, err)
	}
	asked := 0
	f.h.messageRights.firstUse = func(context.Context, rwire.Subject, func() asks.Publisher, string, string) string {
		asked++
		return "pending"
	}
	wake := func(n int) {
		t.Helper()
		f.later.Add(int64(time.Hour))
		key, rec, _ := f.send(n)
		if err := f.h.progressMessageStartSettled(f.run.ctx, key, rec); err != nil {
			t.Fatal(err)
		}
	}
	receiver := rwire.Subject{Account: f.run.d.owner, Program: identity.NormalizeSubjectProgram(f.program)}
	fullTools := func() bool {
		return r.decide(f.run.ctx, receiver, grants.ApplicationMessageFullToolsAction, "app:"+f.actor.Application).Outcome == rwire.DecisionOutcomePermitted
	}

	wake(0)
	calls := f.helper.calls()
	if asked != 0 || len(calls) != 1 || calls[0].LimitHostTools || fullTools() {
		t.Fatalf("carried 0.9.0 permit: asked %d, calls %v, full tools %v", asked, calls, fullTools())
	}

	// The person answers the permit again: it is the person's own now.
	if err := r.policy.Revoke(sender, grants.ApplicationMessageStartAction, current); err != nil {
		t.Fatal(err)
	}
	if err := r.policy.Set(sender, grants.ApplicationMessageStartAction, current, true); err != nil {
		t.Fatal(err)
	}
	wake(1)
	if asked != 0 || len(f.helper.calls()) != 1 {
		t.Fatalf("a person's permit without full tools: asked %d, calls %v", asked, f.helper.calls())
	}
	if err := r.policy.Set(receiver, grants.ApplicationMessageFullToolsAction, "app:"+f.actor.Application, true); err != nil {
		t.Fatal(err)
	}
	wake(2)
	if calls := f.helper.calls(); asked != 0 || len(calls) != 2 || calls[1].LimitHostTools {
		t.Fatalf("a person's permit with full tools: asked %d, calls %v", asked, calls)
	}
}

//go:build windows

package main

import (
	"testing"

	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstraction-identity/listen"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// ASK-O18, ASK-A15: the person's Allow reaches a waiting operator as
// answered, its saved rule as enforced, and the asker's Observe as permitted;
// the enforcing decision then permits on its first call.
func TestPermissionAllowReportsEnforcedOnceItsRuleLands(t *testing.T) {
	f, client, operator := messagePermissionFixture(t)
	ctx := f.run.ctx
	a := f.run.f.a
	defer a.followRights(ctx)()
	questions := askclient.NewOperatorWithTransport(listen.FrameClient{Endpoint: f.permissionEndpoint})
	present, err := questions.ObserveContext(ctx, "", 0)
	if err != nil || present.Outcome != askswire.OperatorPageOutcomePage {
		t.Fatal(present, err)
	}
	asked, err := requestPastBudget(t, ctx, client, messagePermissionIntent("other-agent", "enforced-access"))
	if err != nil || asked.Outcome != askswire.PermissionOutcomePending || asked.Answer == nil {
		t.Fatal(asked, err)
	}
	id := asked.Answer.ID
	if out, err := operator.AnswerPermissionIfPendingContext(ctx, id, "allow"); err != nil || out.Outcome != askswire.OperatorDecisionOutcomeAnswered {
		t.Fatal(out, err)
	}
	if held, err := client.WithContext(ctx).Observe("enforced-access", 0); err != nil || held.Outcome != askswire.PermissionOutcomePending {
		t.Fatal("an Allow read before its rule landed", held, err)
	}
	seen, err := questions.ObserveContext(ctx, present.Next, 0)
	if err != nil {
		t.Fatal(err)
	}
	states := map[askswire.OccurrenceState]bool{}
	for _, c := range seen.Changes {
		if c.ID == id {
			states[c.State] = true
		}
	}
	if !states[askswire.OccurrenceStatePending] || !states[askswire.OccurrenceStateAnswered] || states[askswire.OccurrenceStateEnforced] {
		t.Fatal("changes before the rule landed", seen.Changes)
	}
	waiting := make(chan askswire.OccurrenceChangePage, 1)
	go func() {
		r, err := questions.ObserveContext(ctx, seen.Next, 30000)
		if err != nil {
			t.Error(err)
		}
		waiting <- r
	}()
	revision, _, err := a.rights.policy.SelectorSnapshotContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if edit, err := a.applyPermissionAllow(ctx, f.run.f.panel, revision, id, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatal(edit, err)
	}
	var enforced askswire.OccurrenceChangePage
	select {
	case enforced = <-waiting:
	case <-testWait(t):
		t.Fatal("the landed rule did not reach the waiting operator")
	}
	if len(enforced.Changes) != 1 || enforced.Changes[0].ID != id || enforced.Changes[0].State != askswire.OccurrenceStateEnforced {
		t.Fatal("enforced change", enforced.Changes)
	}
	observed, err := client.WithContext(ctx).Observe("enforced-access", 0)
	if err != nil || observed.Outcome != askswire.PermissionOutcomePermitted || observed.PolicyRevision == "" {
		t.Fatal("the asker did not read its rule standing", observed, err)
	}
	subject := rwire.Subject{Account: a.rights.owner}
	if record, _, _ := a.book.ApplicationRecord(id); record.TypedPermission != nil {
		subject = record.TypedPermission.Effect.Subject
	}
	if got := a.rights.decide(ctx, subject, grants.ApplicationMessageAction, "app:other-agent"); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatal("the first enforcing decision after enforced", got)
	}
}

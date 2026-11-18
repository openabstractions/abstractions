package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"context"
	"testing"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
)

// changingQuestions stands in for the asks operator: every wait returns one
// change at once, and observed counts the waits.
func changingQuestions(t *testing.T, observed *int) {
	t.Helper()
	original := resolvePanelQuestionChanges
	t.Cleanup(func() { resolvePanelQuestionChanges = original })
	resolvePanelQuestionChanges = func(context.Context) (questionChanges, error) {
		return func(_ context.Context, cursor string, _ int64) (asksapi.OccurrenceChangePage, error) {
			page := asksapi.OccurrenceChangePage{Outcome: askclient.OperatorPageOutcomePage, Next: "c"}
			if cursor != "" {
				*observed++
				page.Changes = []asksapi.OccurrenceChange{{ID: "q", Kind: asksapi.OccurrenceKindQuestion, State: asksapi.OccurrenceStateAnswered}}
			}
			return page, nil
		}, nil
	}
}

// questionsChangeOn stands in for the asks operator: a wait returns one
// change once changed closes, and ctx's error before that.
func questionsChangeOn(t *testing.T, changed <-chan struct{}) {
	t.Helper()
	original := resolvePanelQuestionChanges
	t.Cleanup(func() { resolvePanelQuestionChanges = original })
	resolvePanelQuestionChanges = func(context.Context) (questionChanges, error) {
		return func(ctx context.Context, cursor string, _ int64) (asksapi.OccurrenceChangePage, error) {
			page := asksapi.OccurrenceChangePage{Outcome: askclient.OperatorPageOutcomePage, Next: "c"}
			if cursor == "" {
				return page, nil
			}
			select {
			case <-changed:
			case <-ctx.Done():
				return asksapi.OccurrenceChangePage{}, ctx.Err()
			}
			page.Changes = []asksapi.OccurrenceChange{{ID: "q", Kind: asksapi.OccurrenceKindQuestion, State: asksapi.OccurrenceStateAnswered}}
			return page, nil
		}, nil
	}
}

const agentGuidanceSteps = "pending[0].resolve({supported:true,outcome:'unavailable'"

const agentReconnectSteps = `pending[0].resolve(JSON.parse(input.state));await tick();
 assert.equal(el('agent-status').textContent,'Needs attention');
 assert.match(el('agent-guidance').textContent,/Reconnect/);
 assert.equal(el('agent-primary').textContent,'Reconnect');
 assert.equal(el('agent-primary').hidden,false);assert.equal(el('agent-primary').disabled,false);
 el('agent-primary').onclick();assert.equal(pending[1].path,'/connections/codex/add');
 process.exit(0);
 pending[0].resolve({supported:true,outcome:'unavailable'`

package main

import (
	"context"
	"testing"

	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// An app's request decided before the runtime has written the person's
// recorded Allow joins that save and reads what the rules say after it:
// permitted once the Allow is written, refused when the person took the
// answer back meanwhile, and unavailable, never refused, when the caller's
// time ends first.
func TestARequestThatJoinsTheAllowSaveReadsTheRulesAfterIt(t *testing.T) {
	for _, c := range []struct {
		name string
		want rwire.DecisionOutcome
	}{
		{"allow", rwire.DecisionOutcomePermitted},
		{"taken back", rwire.DecisionOutcomeDenied},
		{"caller ends", rwire.DecisionOutcomeUnavailable},
	} {
		t.Run(c.name, func(t *testing.T) {
			shortStart(t)
			options, _ := isolatedRuntime(t)
			a, policy, _ := unopenedAsks(t, options)
			a.openAfterRights(t.Context(), policy, false)
			asksOpened(t, a)
			exe := testProgram(t)
			subject := rwire.Subject{Account: a.rights.owner, Program: exe}
			const action, resource = "abstraction.model/lookup", "hf"
			_, question := a.rights.decideAskingForQuestion(testCaller(t), subject, nil, action, resource)
			if question == "" {
				t.Fatal("the first use asked nothing")
			}
			if _, outcome, err := a.book.AnswerLegacyApplicationAs(question, "allow", true, appProgram("panel"), nil); err != nil || outcome != "answered" {
				t.Fatal(outcome, err)
			}
			caller, end := context.WithCancel(testCaller(t))
			defer end()
			held := make(chan struct{})
			release := make(chan struct{})
			a.flights.afterFence = func() {
				select {
				case <-held:
					return
				default:
				}
				close(held)
				select {
				case <-release:
				case <-t.Context().Done():
				}
			}
			done := make(chan rwire.Decision, 1)
			go func() {
				decision, _ := a.rights.decideAskingForQuestion(caller, subject, nil, action, resource)
				done <- decision
			}()
			select {
			case <-held:
			case <-testCaller(t).Done():
				t.Fatal("the request did not start the save")
			}
			switch c.name {
			case "taken back":
				// The person's Never from the Panel, after the save's fence.
				snapshot, err := a.rights.policy.OperatorSnapshot()
				if err != nil {
					t.Fatal(err)
				}
				never := false
				panel := rwire.Subject{Account: a.rights.owner, Program: appProgram("panel")}
				if edit, err := a.rights.policy.ChangeRule(snapshot.Revision, subject, action, resource, rights.RuleEdit{Permit: &never, By: panel}, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
					t.Fatalf("the Never: %+v %v", edit, err)
				}
			case "caller ends":
				end()
			}
			var got rwire.Decision
			if c.name == "caller ends" {
				got = <-done
				close(release)
			} else {
				close(release)
				got = <-done
			}
			if got.Outcome != c.want {
				t.Fatalf("the request reads %v, want %v", got.Outcome, c.want)
			}
		})
	}
}

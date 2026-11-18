package main

import (
	"context"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstraction-facade/go/client"
)

// registerAllowingName registers through register and, when the new name
// waits for the person, allows its question through the operator, as the
// person does in the popup, and registers again.
func registerAllowingName(t *testing.T, ctx context.Context, machine *client.Machine, name string, register func() (wire.ApplicationChange, error)) (wire.ApplicationChange, error) {
	t.Helper()
	change, err := register()
	if err != nil || change.Outcome != wire.ApplicationOutcomeForbidden || change.Reason != receiveNamePending {
		return change, err
	}
	questions, err := machine.ResolveAsksOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := machine.ResolveRightsOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	page, err := questions.ListQuestionsContext(ctx, "", 64)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range page.Records {
		if _, action, resource, ok := asks.FirstUse(r.Key, r.About, r.Text); ok && r.Option == "" && action == grants.ApplicationReceiveAction && resource == "app:"+name {
			if answered, err := grants.AnswerQuestion(ctx, questions, policy, probeSelf().Account, r.ID, "allow"); err != nil || answered.Decision.Outcome.String() != "answered" {
				t.Fatalf("allow %s's name: %+v %v", name, answered, err)
			}
			return register()
		}
	}
	t.Fatalf("%s waits for a name question that is not open", name)
	return change, err
}

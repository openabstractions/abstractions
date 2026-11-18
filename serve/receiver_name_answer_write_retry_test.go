package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// failingRuleWrites is the runtime's rights operator whose first fail
// Allow completions end on a closed connection, as a dropped exchange does.
// Reconnect counts the fresh connections AnswerQuestion asks for.
type failingRuleWrites struct {
	*rightsclient.Operator
	fail       int
	reconnects int
}

func (f *failingRuleWrites) ApplyFirstUseAllowContext(ctx context.Context, expected, id string) (rightsclient.PolicyEdit, error) {
	if f.fail > 0 {
		f.fail--
		return rightsclient.PolicyEdit{}, io.ErrClosedPipe
	}
	return f.Operator.ApplyFirstUseAllowContext(ctx, expected, id)
}

func (f *failingRuleWrites) Reconnect() { f.reconnects++ }

// TestNameAllowRuleWriteRetriesOnAFreshConnection answers a receiver name
// question as the Panel does. A rule write that fails once lands on retry; a
// write that keeps failing returns its error with the answer recorded. The
// runtime completes the recorded Allow either way: the app registers with no
// new question.
func TestNameAllowRuleWriteRetriesOnAFreshConnection(t *testing.T) {
	options := gatedRuntime(t)
	ctx := t.Context()
	machine := client.NewVerified(options.endpoint, runtimeExpectation(t))
	apps, err := machine.ResolveApplicationsV2(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	questions, err := machine.ResolveAsksOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	operator, err := machine.ResolveRightsOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	openQuestion := func(name string) string {
		page, err := questions.ListQuestionsContext(ctx, "", 64)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range page.Records {
			if _, action, resource, ok := asks.FirstUse(r.Key, r.About, r.Text); ok && r.Option == "" && action == grants.ApplicationReceiveAction && resource == "app:"+name {
				return r.ID
			}
		}
		return ""
	}
	for _, c := range []struct {
		name    string
		fail    int
		landed  bool
		outcome wire.ApplicationOutcome
	}{
		{"retry-lands", 1, true, wire.ApplicationOutcomeApplied},
		{"retry-fails", 100, false, wire.ApplicationOutcomeApplied},
	} {
		descriptor := wire.ApplicationDescriptor{Name: c.name, Program: filepath.Join(options.stateDir, c.name+".exe"), Title: c.name}
		// The Allow pins the image of the program that asked: the app's
		// program is a file on disk, as an installed app's is.
		if err := os.WriteFile(descriptor.Program, []byte("the app "+c.name), 0o600); err != nil {
			t.Fatal(err)
		}
		register := func() (wire.ApplicationChange, error) { return apps.WithContext(ctx).Register(descriptor) }
		if first, err := register(); err != nil || first.Reason != receiveNamePending {
			t.Fatalf("%s first registration: %+v %v", c.name, first, err)
		}
		id := openQuestion(c.name)
		if id == "" {
			t.Fatalf("%s: no name question", c.name)
		}
		rules := &failingRuleWrites{Operator: operator, fail: c.fail}
		answered, err := grants.AnswerQuestion(ctx, questions, rules, probeSelf().Account, id, "allow")
		if answered.Decision.Outcome.String() != "answered" || (err == nil) != c.landed || rules.reconnects == 0 {
			t.Fatalf("%s answer: %+v %v reconnects=%d", c.name, answered, err, rules.reconnects)
		}
		again, err := register()
		if err != nil || again.Outcome != c.outcome {
			t.Fatalf("%s registration after the answer: %+v %v", c.name, again, err)
		}
		if openQuestion(c.name) != "" {
			t.Fatalf("%s asked again", c.name)
		}
	}
}

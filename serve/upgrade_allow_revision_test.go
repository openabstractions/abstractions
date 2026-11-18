package main

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/privatedir/privatetest"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// movingRevision is the runtime's rights operator while the runtime writes
// another program's rule between the answer's list and its write, as a
// provider's first start after an upgrade does. Every write goes to the real
// service.
type movingRevision struct {
	*rightsclient.Operator
	t     *testing.T
	other rwire.PolicyRule
	moves int
}

func (m *movingRevision) ApplyFirstUseAllowContext(ctx context.Context, expected, id string) (rightsclient.PolicyEdit, error) {
	if m.moves > 0 {
		m.moves--
		m.other.Permit = !m.other.Permit
		edit, err := m.SetRuleForContext(ctx, expected, m.other, 0, "provider add")
		if err != nil || edit.Outcome != rightsclient.PolicyEditOutcomeApplied {
			m.t.Fatalf("the concurrent rule: %+v %v", edit, err)
		}
	}
	return m.Operator.ApplyFirstUseAllowContext(ctx, expected, id)
}

// TestUpgradedAllowLandsWhileOtherRulesAreWritten starts the runtime on a
// record set whose operator rules a 0.9.0 publisher move took, asks for a
// name, answers Allow as the Panel does while other rules are being written,
// and registers again. An Allow that never lands says so and logs its cause.
func TestUpgradedAllowLandsWhileOtherRulesAreWritten(t *testing.T) {
	owned, err := fileid.Resolve(t.Context(), fileid.Self, privatetest.Dir(t), fileid.Options{})
	if err != nil {
		t.Fatal(err)
	}
	state, started := filepath.Join(owned.Path(), "private"), false
	t.Run("0.9.0", func(t *testing.T) {
		gatedRuntimeIn(t, state, nil)
		started = true
	})
	if !started {
		t.Skip("Program proof unavailable on this transport")
	}
	self := probeSelf()
	publisherMove(t, filepath.Join(state, "rights", "decisions.json"), rwire.Subject{Account: self.Account, Program: self.Program},
		"publisher:Open Source Developer;Open Source Developer Example;LV;;/OpenAbstractions Panel;Abstraction Panel.exe")

	options := gatedRuntimeIn(t, state, nil)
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
	for _, c := range []struct {
		name    string
		moves   int
		outcome wire.ApplicationOutcome
	}{
		{"quiet-app", 0, wire.ApplicationOutcomeApplied},
		{"busy-app", 2, wire.ApplicationOutcomeApplied},
		{"never-lands", 1000, wire.ApplicationOutcomeForbidden},
	} {
		descriptor := wire.ApplicationDescriptor{Name: c.name, Program: filepath.Join(options.stateDir, c.name+".exe"), Title: c.name}
		if first, err := apps.WithContext(ctx).Register(descriptor); err != nil || first.Reason != receiveNamePending {
			t.Fatalf("%s first registration: %+v %v", c.name, first, err)
		}
		page, err := questions.ListQuestionsContext(ctx, "", 64)
		if err != nil {
			t.Fatal(err)
		}
		id := ""
		for _, r := range page.Records {
			if _, action, resource, ok := asks.FirstUse(r.Key, r.About, r.Text); ok && r.Option == "" && action == grants.ApplicationReceiveAction && resource == "app:"+c.name {
				id = r.ID
			}
		}
		if id == "" {
			t.Fatalf("%s: no name question", c.name)
		}
		rules := &movingRevision{Operator: operator, t: t, moves: c.moves, other: rwire.PolicyRule{
			Subject: rwire.Subject{Account: self.Account, Program: filepath.Join(options.stateDir, "provider.exe")},
			Action:  grants.ApplicationReceiveAction, Resource: "app:provider-" + c.name}}
		var logged lockedBuffer
		saved := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
		answered, err := grants.AnswerQuestion(ctx, questions, rules, self.Account, id, "allow")
		slog.SetDefault(saved)
		if err != nil || answered.Decision.Outcome.String() != "answered" || answered.Edit == nil {
			t.Fatalf("%s answer: %+v %v", c.name, answered, err)
		}
		landed := c.outcome == wire.ApplicationOutcomeApplied
		if (answered.Edit.Outcome == rightsclient.PolicyEditOutcomeApplied) != landed {
			t.Errorf("%s: the Allow's rule write ended %v", c.name, answered.Edit.Outcome)
		}
		if said := strings.Contains(logged.String(), "its rule was not written") && strings.Contains(logged.String(), "outcome=conflict"); said == landed {
			t.Errorf("%s: landed=%v, log:\n%s", c.name, landed, logged.String())
		}
		if again, err := apps.WithContext(ctx).Register(descriptor); err != nil || again.Outcome != c.outcome {
			t.Errorf("%s registration after the answer: %+v %v", c.name, again, err)
		}
	}
}

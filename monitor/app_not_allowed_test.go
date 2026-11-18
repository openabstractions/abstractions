package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"reflect"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// After an update an app stays connected: a request nothing decides on is
// listed as not allowed yet, a request a rule, Block or default decides is
// not, and an agent host without answering lists Answer questions.
func TestAppPageListsWhatIsNotAllowedYet(t *testing.T) {
	manifest := &registration.Manifest{Name: "example.app", Requests: []registration.RequestedPermission{
		{Action: "abstraction.asks/question.ask", Resource: registration.Raw(`"app:example.app"`), Purpose: "Ask you questions"},
		{Action: "abstraction.inference/model.call", Resource: registration.Raw(`"model:*"`), Purpose: "Use your local models"},
		{Action: "abstraction.download/file.fetch", Resource: registration.Raw(`"site:example.test"`), Purpose: "Download files"},
		{Action: "abstraction.download/file.fetch", Resource: registration.Raw(`"site:example.test"`), Purpose: "Download files"},
		{Action: "example/command", Resource: registration.Raw(`{"app":"example.app","command":"open"}`), Purpose: "Open its own windows"},
	}}
	source := func(s rwire.DecisionSource) *rwire.DecisionSource { return &s }
	decided := map[string]rwire.DecisionExplanation{
		"abstraction.asks/question.ask":    {Outcome: rwire.DecisionOutcomePermitted, Source: source(rwire.DecisionSourceOwnRule)},
		"abstraction.inference/model.call": {Outcome: rwire.DecisionOutcomeDenied, Source: source(rwire.DecisionSourceTypedBlock)},
		"abstraction.download/file.fetch":  {Outcome: rwire.DecisionOutcomeDenied, Source: source(rwire.DecisionSourceNone)},
	}
	asked := 0
	explain := func(action, _ string) (rwire.DecisionExplanation, error) {
		asked++
		return decided[action], nil
	}
	got := notAllowedRequests(manifest, true, false, explain)
	want := []appNotAllowed{{Label: "Download files"}, {Label: "Answer other apps' questions for you"}}
	if !reflect.DeepEqual(got, want) || asked != 3 {
		t.Fatalf("not allowed = %+v after %d decisions, want %+v after 3", got, asked, want)
	}
	if got := notAllowedRequests(manifest, true, true, explain); len(got) != 1 || got[0].Label != "Download files" {
		t.Fatalf("with answering allowed: %+v", got)
	}
	failing := func(string, string) (rwire.DecisionExplanation, error) {
		return rwire.DecisionExplanation{}, errors.New("unavailable")
	}
	if got := notAllowedRequests(manifest, false, false, failing); len(got) != 0 {
		t.Fatalf("an unreadable decision lists %+v", got)
	}
	saved := appStates
	t.Cleanup(func() { appStates = saved })
	for state, asks := range map[applications.ConnectionState]bool{applications.ConnectionStateConnected: true,
		applications.ConnectionStateTurnedOff: false, applications.ConnectionStateNotTurnedOn: false} {
		appStates = func(context.Context) ([]applications.ApplicationConnection, error) {
			return []applications.ApplicationConnection{{Application: "example.app", State: state}}, nil
		}
		facts := appFacts{RulesOutcome: "page"}
		(&servicePanel{}).appNotAllowedFacts(t.Context(), "example.app", &facts)
		if appAsksWhenUsed(t.Context(), "example.app") != asks || (!asks && len(facts.NotAllowed) != 0) {
			t.Fatalf("an app %s lists Not allowed yet: %v", state, !asks)
		}
	}
	entry := &fwire.ApplicationEntry{Descriptor: fwire.ApplicationDescriptor{Name: "example.app", Title: "Example"}, Scope: fwire.ScopeLocal}
	page := appPageFragment("k", "windows", "example.app", entry, true, "", nil, "", "", "")
	if !strings.Contains(page, `id="app-not-allowed"`) || !strings.Contains(page, "Not allowed yet") || !strings.Contains(page, "renderAppNotAllowed(f.notAllowed||[])") {
		t.Fatal("the app page has no Not allowed yet group drawn from the facts")
	}
}

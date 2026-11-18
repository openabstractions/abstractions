package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// hostDoor reads a Panel manifest whose agent section declares host.
type hostDoor struct{ host *registration.AgentHost }

func (d hostDoor) ReadPanel(application string) (applications.PanelReading, error) {
	return applications.PanelReading{Outcome: applications.OutcomePage, Application: application, Manifest: &registration.PanelManifest{Name: application, AgentHost: d.host,
		Panel: &registration.PanelDeclaration{Sections: []registration.PanelSection{{Kind: registration.PanelSectionKindAgent}}}}}, nil
}

func (hostDoor) ReadBoxGrants(string) (applications.BoxGrants, error) {
	return applications.BoxGrants{Outcome: applications.OutcomeUnknown}, nil
}

func (hostDoor) GrantBoxFolder(string, string, string, bool) (applications.BoxGrants, error) {
	return applications.BoxGrants{Outcome: applications.OutcomeUnknown}, nil
}

// The answering right belongs to the app's declared host, never to its
// helper: the host's yes keeps answering out of Not allowed yet and shows
// it as allowed, the host's no lists it, and a host that does not resolve
// lists nothing.
func TestNotAllowedYetReadsTheDeclaredHostsAnswering(t *testing.T) {
	local := t.TempDir()
	host := &registration.AgentHost{Program: "Programs/Example/example.exe", Signer: "authenticode-dn-sha256:" + "ab"}
	hostProgram := filepath.Join(local, "Programs", "Example", "example.exe")
	savedDoor, savedLocal, savedStates, savedNative, savedReader := appPanelDoor, appLocalAppData, appStates, appPageNative, appDefaultsReader
	t.Cleanup(func() {
		appPanelDoor, appLocalAppData, appStates, appPageNative, appDefaultsReader = savedDoor, savedLocal, savedStates, savedNative, savedReader
	})
	appLocalAppData = func() (string, error) { return local, nil }
	appStates = func(context.Context) ([]applications.ApplicationConnection, error) { return nil, nil }
	appPageNative = func(*servicePanel, context.Context, string) (setupApplications, error) { return nil, errors.New("not native") }
	own, none := rwire.DecisionSourceOwnRule, rwire.DecisionSourceNone
	for _, c := range []struct {
		name      string
		host      *registration.AgentHost
		permitted bool
		listed    bool
		allowed   bool
	}{
		{"host holds the rule", host, true, false, true},
		{"host lacks the rule", host, false, true, false},
		{"host unresolved", &registration.AgentHost{Program: "../outside.exe", Signer: host.Signer}, false, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			appPanelDoor = func(context.Context) (appPanelOperator, error) { return hostDoor{host: c.host}, nil }
			explained := map[string]rwire.DecisionExplanation{}
			if c.permitted {
				explained[asks.AnswerAction+" "+rights.MetaScopeApps] = rwire.DecisionExplanation{Outcome: rwire.DecisionOutcomePermitted, Source: &own}
			} else {
				explained[asks.AnswerAction+" "+rights.MetaScopeApps] = rwire.DecisionExplanation{Outcome: rwire.DecisionOutcomeNotGranted, Source: &none}
			}
			reader := &hostOnlyDefaults{fakeAppDefaults{explained: explained}, hostProgram}
			appDefaultsReader = func(context.Context) (appDefaultsRead, error) { return reader, nil }
			facts := appFacts{RulesOutcome: "page", Subject: &rightsclient.Subject{Program: filepath.Join(local, "helper.exe")}}
			(&servicePanel{}).appNotAllowedFacts(t.Context(), "example.app", &facts)
			listed := len(facts.NotAllowed) == 1 && facts.NotAllowed[0].Label == answerQuestionsLabel
			if listed != c.listed || len(facts.NotAllowed) > 1 {
				t.Fatalf("Not allowed yet = %+v, want answering listed %v", facts.NotAllowed, c.listed)
			}
			if allowed := facts.Assistant != nil && facts.Assistant.Program == hostProgram; allowed != c.allowed {
				t.Fatalf("allowed answering row = %+v, want %v", facts.Assistant, c.allowed)
			}
		})
	}
}

// hostOnlyDefaults answers the answering decision only for host; any other
// program, such as the helper, holds nothing.
type hostOnlyDefaults struct {
	fakeAppDefaults
	host string
}

func (h *hostOnlyDefaults) ExplainForContext(ctx context.Context, s rightsclient.Subject, action, resource string) (rwire.DecisionExplanation, error) {
	if s.Program != h.host {
		none := rwire.DecisionSourceNone
		return rwire.DecisionExplanation{Outcome: rwire.DecisionOutcomeNotGranted, Source: &none}, nil
	}
	return h.fakeAppDefaults.ExplainForContext(ctx, s, action, resource)
}

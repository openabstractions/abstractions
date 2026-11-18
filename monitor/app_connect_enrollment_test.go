package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// turnOnOperator records the runtime's Connect presses.
type turnOnOperator struct {
	removedOperatorFixture
	revisions []string
}

func (f *turnOnOperator) ConnectRemoval(_ context.Context, name, revision string) (applications.ConnectResult, error) {
	f.connected, f.revisions = append(f.connected, name), append(f.revisions, revision)
	return applications.ConnectResult{Outcome: applications.ConnectOutcomeApplied}, nil
}

// turnOnAgent presses Turn on on an agent's app page while the runtime's
// row of the app is row, and returns the reply and the operator.
func turnOnAgent(t *testing.T, row applications.ApplicationConnection) (appActionReply, *turnOnOperator) {
	t.Helper()
	_, p := appPagePanel(t, true)
	f := &turnOnOperator{}
	removed := appRemovedOperator
	t.Cleanup(func() { appRemovedOperator = removed })
	appRemovedOperator = func(*servicePanel, context.Context) (removedAppsOperator, error) { return f, nil }
	stubAppStates(t, row)
	body, err := json.Marshal(appActionBody{Confirm: true})
	if err != nil {
		t.Fatal(err)
	}
	rec := appPagePost(t, p, "/app/"+row.Application+"/connect", string(body))
	var reply appActionReply
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
		t.Fatal(rec.Body.String(), err)
	}
	return reply, f
}

// Turn on of every agent integration is the runtime's operator@1 Connect
// at its row's revision; the Panel checks no folder and enrolls nothing.
func TestEveryAgentTurnOnIsTheRuntimesConnect(t *testing.T) {
	for _, base := range integrations.Helpers() {
		reply, f := turnOnAgent(t, applications.ApplicationConnection{Application: base, Title: "OpenAbstractions for App", Revision: "r7", State: applications.ConnectionStateNotTurnedOn})
		if len(f.connected) != 1 || f.connected[0] != base || f.revisions[0] != "r7" {
			t.Fatalf("%s: Connect %v at %v", base, f.connected, f.revisions)
		}
		if reply.Outcome != "applied" || reply.Message != "App is connected." {
			t.Fatalf("%s: %+v", base, reply)
		}
	}
}

// Without OpenCode on this PC the runtime's row reads app_missing:
// Turn on answers as before and presses nothing.
func TestOpenCodeConnectWithoutOpenCodeAsksToInstallItFirst(t *testing.T) {
	helper := integrations.HelperOf(string(setup.AgentParty("opencode")))
	reply, f := turnOnAgent(t, applications.ApplicationConnection{Application: helper, Title: "OpenCode", Revision: "r1", State: applications.ConnectionStateAppMissing})
	if reply.Outcome != "unavailable" || reply.Message != "Install OpenCode first, then connect." || len(f.connected) != 0 {
		t.Fatalf("%+v, connected %v", reply, f.connected)
	}
	if !strings.Contains(reply.Message, "OpenCode") {
		t.Fatal(reply.Message)
	}
}

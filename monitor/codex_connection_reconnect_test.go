package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// A saved Codex connection whose integration is no longer enrolled reads as
// needing a reconnect, and its page offers Reconnect through Connect's route.
func TestCodexPageOffersReconnectWhenEnrollmentIsGone(t *testing.T) {
	c := codexPanelFixture(t)
	c.helperState = func(context.Context, string, string) agentHelperReading { return agentHelperReading{State: "current"} }
	c.enrolled = func(_ context.Context, program string) (bool, error) {
		if program != "owned-helper" {
			t.Fatal(program)
		}
		return false, nil
	}
	c.command = func(context.Context, string, ...string) ([]byte, error) {
		return json.Marshal(codexConnectionView{Outcome: "page", Scope: "user", Owned: true, Registration: "saved", Program: "owned-helper"})
	}
	view, err := c.read(t.Context())
	if err != nil || !view.Reconnect {
		t.Fatal(view, err)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is required for the Panel receiver")
	}
	state, _ := json.Marshal(view)
	input, _ := json.Marshal(map[string]string{"script": agentConnectionScriptForTest(t, codexConnectionsPage, ""), "markup": strings.Split(codexConnectionsPage, "<script>")[0], "state": string(state)})
	command := exec.CommandContext(t.Context(), node, "-e", strings.Replace(agentGuidanceFixture, agentGuidanceSteps, agentReconnectSteps, 1))
	command.Stdin = bytes.NewReader(input)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, output)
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

// An enrollment read the runtime cannot answer now leaves a saved Codex
// connection as it was; only an unknown application or a page whose entry is
// not enrolled reads as lost.
func TestCodexPageKeepsConnectionWhenEnrollmentReadIsUnavailable(t *testing.T) {
	startsInstalledHelper(t)
	c := codexPanelFixture(t)
	c.helperState = func(context.Context, string, string) agentHelperReading { return agentHelperReading{State: "current"} }
	answer := applications.AgentEnrollmentResult{Outcome: applications.OutcomeUnavailable}
	c.enrolled = func(context.Context, string) (bool, error) { return agentEnrollmentHeld(answer) }
	c.command = func(context.Context, string, ...string) ([]byte, error) {
		return json.Marshal(codexConnectionView{Outcome: "page", Scope: "user", Owned: true, Registration: "saved", Program: "owned-helper"})
	}
	view, err := c.read(t.Context())
	if err != nil || view.Reconnect {
		t.Fatal(view, err)
	}
	answer = applications.AgentEnrollmentResult{Outcome: applications.OutcomeUnknown}
	if view, err = c.read(t.Context()); err != nil || !view.Reconnect {
		t.Fatal(view, err)
	}
}

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// startsInstalledHelper reads every saved link as starting the installed
// helper.
func startsInstalledHelper(t *testing.T) {
	t.Helper()
	saved := startsEarlierHelper
	startsEarlierHelper = func(setup.AgentParty, string) bool { return false }
	t.Cleanup(func() { startsEarlierHelper = saved })
}

// Claude's settings still start a per-account helper an earlier
// OpenAbstractions installed. The page offers one working Reconnect and says
// why.
func TestClaudePageOffersReconnectOverAnEarlierHelper(t *testing.T) {
	saved := startsEarlierHelper
	startsEarlierHelper = func(party setup.AgentParty, program string) bool {
		return party == setup.AgentClaude && strings.Contains(program, "earlier")
	}
	t.Cleanup(func() { startsEarlierHelper = saved })
	folder := t.TempDir()
	row := claudeSavedConnection{Project: folder, ProjectKey: "project", Program: filepath.Join(folder, "earlier", "oa-claude-integration.exe"), ProgramKey: "helper", Name: "OpenAbstractions", Registration: "saved", Kind: "user"}
	c := &claudePanelConnections{state: func() (string, error) { return folder, nil },
		image:       func(context.Context) (claudePanelImage, error) { return &claudePanelFixtureImage{}, nil },
		cli:         func(context.Context) (claudePanelCLI, error) { return &claudePanelFixtureCLI{}, nil },
		helperState: func(context.Context, string, string) agentHelperReading { return agentHelperReading{State: "unknown"} },
		command: func(context.Context, string, ...string) ([]byte, error) {
			return json.Marshal(map[string]any{"outcome": "page", "connections": []claudeSavedConnection{row}})
		}}
	c.register = c.saveProject
	view, err := c.read(t.Context())
	if err != nil || !view.Reconnect || view.ReconnectReason != reconnectOlderConnector {
		t.Fatalf("%+v %v", view, err)
	}
	view.Supported, view.RegistrationAvailable = true, true
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is required for the Panel receiver")
	}
	state, _ := json.Marshal(view)
	page := claudeConnectionsPage
	input, _ := json.Marshal(map[string]string{"script": agentConnectionScriptForTest(t, page, ""), "markup": strings.Split(page, "<script>")[0], "state": string(state)})
	steps := strings.Replace(strings.Replace(agentReconnectSteps, "/connections/codex/add", "/connections/claude/connect", 1), "/Reconnect/", "/Claude still starts an older OpenAbstractions connector\\. Reconnect/", 1)
	command := exec.CommandContext(t.Context(), node, "-e", strings.Replace(agentGuidanceFixture, agentGuidanceSteps, steps, 1))
	command.Stdin = bytes.NewReader(input)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, output)
	}
}

// Every agent's Connect says the command's own reason and keeps the whole
// error for Technical details.
func TestConnectFailureSaysTheCommandsReason(t *testing.T) {
	for reason := range agentSetupReasons {
		op, why := panelPluginDiagnostic([]byte("private text\nOA_AGENT_SETUP_ERROR claude " + reason + "\n"))
		err := error(&panelConfigurationError{stage: "command_exit", cause: errors.New("refused"), exitCode: 1, pluginOperation: op, pluginReason: why})
		sentence := agentConnectFailure(fmt.Errorf("MCP entry: %w", err), claudeConnectionTitle)
		if op != "setup_claude" || why != reason || !strings.Contains(sentence, "Claude") || len(sentence) > 160 || strings.ContainsAny(sentence, "{}:\\") || !strings.HasSuffix(sentence, ".") {
			t.Errorf("%s: %s %s %q", reason, op, why, sentence)
		}
	}
	if op, _ := panelPluginDiagnostic([]byte("OA_AGENT_SETUP_ERROR claude private-value")); op != "" {
		t.Fatal("an unknown reason was accepted")
	}
	missing := fmt.Errorf("helper: %w at a folder; install it", setup.ErrNoInstalledAgentImage)
	p := &servicePanel{}
	t.Cleanup(func() { noteAgentAttention("codex", "") })
	p.codexConnections = codexPanelFixture(t)
	p.codexConnections.prepare = func(context.Context) (claudePanelImage, error) { return nil, missing }
	mux := http.NewServeMux()
	p.codexConnectionRoutes(mux, "key")
	request := httptest.NewRequest(http.MethodPost, "/connections/codex/add", strings.NewReader(`{"revision":"1"}`))
	request.Header.Set("X-Panel-Key", "key")
	answer := httptest.NewRecorder()
	mux.ServeHTTP(answer, request)
	if first, _, _ := strings.Cut(answer.Body.String(), "\n"); answer.Code != http.StatusServiceUnavailable || first != "OpenAbstractions for Codex isn't installed. Install it from the Catalog, then connect." {
		t.Fatalf("Codex without its integration: %d %s", answer.Code, answer.Body)
	}
	if agentAttentionFor("codex") == "" {
		t.Fatal("the Apps row keeps no reason")
	}
}

// A name an earlier helper holds goes to the installed one when the service
// moves it, and Connect names the holder when it does not.
func TestConnectRegistersOverAnEarlierHelper(t *testing.T) {
	for _, moves := range []bool{true, false} {
		image := programImage(t, "installed.exe")
		holder := programImage(t, "earlier.exe").Program()
		client := contextEnrollmentClient{read: func(context.Context, string) (applications.AgentEnrollmentResult, error) {
			return applications.AgentEnrollmentResult{Outcome: applications.OutcomePage, Enrollment: &applications.AgentEnrollment{Application: claudeIntegrationApplication, Program: holder, Revision: "r", State: applications.AgentEnrollmentStateEnrolled}}, nil
		}}
		state, err := agentConnectionSetup(t.Context(), image, client, func(_ context.Context, d fwire.ApplicationDescriptor) (fwire.ApplicationChange, error) {
			if d.Program != image.Program() {
				t.Fatalf("registered %s", d.Program)
			}
			if !moves {
				return fwire.ApplicationChange{Outcome: fwire.ApplicationOutcomeConflict, Reason: "name"}, nil
			}
			holder = d.Program
			return fwire.ApplicationChange{Outcome: fwire.ApplicationOutcomeApplied}, nil
		}, claudeIntegrationApplication, "Claude integration", true, nil)
		if moves && (err != nil || state != "enrolled") {
			t.Fatal(state, err)
		}
		if !moves && (!errors.Is(err, errAgentNameHeld) || !strings.Contains(agentConnectFailure(err, "Claude"), "still holds Claude's name")) {
			t.Fatal(state, err)
		}
	}
}

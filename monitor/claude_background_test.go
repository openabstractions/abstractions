package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-identity/fileid"
)

func backgroundFixture(t *testing.T) (*claudePanelConnections, *[]string) {
	t.Helper()
	commands := []string{}
	watchStates := map[string]string{"messages": "unreviewed", "asks": "unreviewed"}
	root := t.TempDir()
	c := &claudePanelConnections{revision: 1, rows: []claudeSavedConnection{{Kind: "user", Registration: "saved", Program: keptHelperProgram, ProgramKey: "fixture-key", HelperState: "current"}}, state: func() (string, error) { return root, nil }, image: func(context.Context) (claudePanelImage, error) { return &claudePanelFixtureImage{}, nil }, cli: func(context.Context) (claudePanelCLI, error) { return &claudePanelFixtureCLI{}, nil }, prepare: func(context.Context) (claudePanelImage, error) {
		return &claudePanelFixtureImage{program: keptHelperProgram}, nil
	}, admit: func(context.Context, claudePanelImage) (claudePanelImage, error) {
		return &claudePanelFixtureImage{program: keptHelperProgram}, nil
	}}
	c.command = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		commands = append(commands, fmt.Sprint(args))
		if args[0] == "connections" {
			return json.Marshal(map[string]any{"outcome": "page", "connections": c.rows})
		}
		if args[0] == "watch-permission" {
			scope := "messages"
			if args[len(args)-1] == "asks" {
				scope = "asks"
			}
			if args[2] == "enable" {
				watchStates[scope] = "owned"
			}
			if args[2] == "disable" {
				watchStates[scope] = "disabled"
			}
			return json.Marshal(claudeBackgroundState{Outcome: "page", State: watchStates[scope], Preserved: args[2] == "disable"})
		}
		if args[0] == "plugin" || args[0] == "connect" {
			return []byte("verified"), nil
		}
		return nil, errors.New("unexpected command")
	}
	return c, &commands
}

func TestClaudeBackgroundEnableAndDisableKeepConnection(t *testing.T) {
	c, commands := backgroundFixture(t)
	result, err := c.setBackground(context.Background(), "1", "enable")
	if err != nil || result.State != "owned" || len(*commands) != 4 {
		t.Fatal(result, err, *commands)
	}
	if (*commands)[1][:17] != "[watch-permission" || (*commands)[3][:7] != "[plugin" {
		t.Fatal(*commands)
	}
	*commands = nil
	result, err = c.setBackground(context.Background(), "1", "disable")
	if err != nil || result.State != "disabled" || !result.Preserved || len(*commands) != 4 || len(c.rows) != 1 {
		t.Fatal(result, err, *commands)
	}
	if (*commands)[1][:17] != "[watch-permission" || (*commands)[2][:17] != "[watch-permission" || (*commands)[3][:7] != "[plugin" {
		t.Fatal(*commands)
	}
}

func TestClaudeBackgroundStaleViewChangesNothing(t *testing.T) {
	c, commands := backgroundFixture(t)
	if _, err := c.setBackground(context.Background(), "stale", "enable"); err == nil || len(*commands) != 0 {
		t.Fatal(err, *commands)
	}
}

func TestClaudeBackgroundAsksEnableAfterMessagesDisableAndMaintenance(t *testing.T) {
	c, commands := backgroundFixture(t)
	defer c.close()
	for _, step := range []struct{ scope, action string }{{"messages", "enable"}, {"messages", "disable"}, {"asks", "enable"}} {
		if _, err := c.setBackgroundScope(context.Background(), "1", step.action, step.scope); err != nil {
			t.Fatal(step, err, *commands)
		}
	}
	*commands = nil
	if err := c.updateUserMod(context.Background(), &claudePanelFixtureImage{program: keptHelperProgram}); err != nil {
		t.Fatal(err)
	}
	if len(*commands) != 3 || !strings.Contains((*commands)[1], "--scope asks") || !strings.Contains((*commands)[2], "[plugin claude install") {
		t.Fatal("approved Asks companion maintenance did not run", *commands)
	}
	if _, err := c.setBackgroundScope(context.Background(), "1", "disable", "asks"); err != nil {
		t.Fatal(err)
	}
	*commands = nil
	if err := c.updateUserMod(context.Background(), &claudePanelFixtureImage{program: keptHelperProgram}); err != nil {
		t.Fatal(err)
	}
	for _, command := range *commands {
		if strings.Contains(command, "[plugin") {
			t.Fatal("all-disabled maintenance installed companion", *commands)
		}
	}
}

func TestClaudeBackgroundStatusUsesOnlyReceiptCommand(t *testing.T) {
	c, commands := backgroundFixture(t)
	result := c.readBackground(context.Background())
	if result.State != "unreviewed" || len(*commands) != 1 {
		t.Fatal(result, *commands)
	}
	expected := []string{"[watch-permission claude status --state-dir"}
	if !reflect.DeepEqual([]string{(*commands)[0][:len(expected[0])]}, expected) {
		t.Fatal(*commands)
	}
}

func TestClaudeBackgroundChangedConnectionAfterPressWritesNoHostRule(t *testing.T) {
	c, commands := backgroundFixture(t)
	admit := c.admit
	c.admit = func(ctx context.Context, image claudePanelImage) (claudePanelImage, error) {
		c.rows[0].Registration = "changed"
		return admit(ctx, image)
	}
	if _, err := c.setBackground(context.Background(), "1", "enable"); err == nil || len(*commands) != 1 || (*commands)[0][:12] != "[connections" {
		t.Fatal(err, *commands)
	}
}

func TestClaudeBackgroundDisabledIntentSurvivesConnectAndHelperMaintenance(t *testing.T) {
	c, commands := backgroundFixture(t)
	c.userMod = true
	c.enroll = func(context.Context, claudePanelImage) (string, error) { return "enrolled", nil }
	defer c.close()
	removed, err := c.setBackground(context.Background(), "1", "disable")
	if err != nil || removed.State != "disabled" || !removed.Preserved {
		t.Fatal(removed, err)
	}
	*commands = nil
	throughGateway(t, c)
	saved, err := c.saveProject(context.Background(), fileid.FileID{})
	if err != nil || saved.Outcome != "saved" || saved.Companion != "disabled" {
		t.Fatal(saved, err)
	}
	image := &claudePanelFixtureImage{program: keptHelperProgram}
	if err := c.updateUserMod(context.Background(), image); err != nil {
		t.Fatal(err)
	}
	for _, command := range *commands {
		if len(command) >= 7 && command[:7] == "[plugin" {
			t.Fatal("maintenance re-enabled disabled companion", *commands)
		}
	}
	*commands = nil
	enabled, err := c.setBackground(context.Background(), "1", "enable")
	if err != nil || enabled.State != "owned" {
		t.Fatal(enabled, err, *commands)
	}
	installs := 0
	for _, command := range *commands {
		if len(command) >= 7 && command[:7] == "[plugin" {
			installs++
		}
	}
	if installs != 1 {
		t.Fatal("explicit Enable did not restore the companion", *commands)
	}
}

func TestClaudeBackgroundDisablePreservesApprovedSiblingAndFailedUndoCompanion(t *testing.T) {
	for _, scope := range []string{"messages", "asks"} {
		for _, sibling := range []string{"owned", "preexisting"} {
			t.Run(scope+"/"+sibling, func(t *testing.T) {
				c, commands := backgroundFixture(t)
				original := c.command
				c.command = func(ctx context.Context, program string, args ...string) ([]byte, error) {
					if args[0] == "watch-permission" && args[2] == "status" {
						*commands = append(*commands, fmt.Sprint(args))
						return json.Marshal(claudeBackgroundState{Outcome: "page", State: sibling})
					}
					return original(ctx, program, args...)
				}
				if _, err := c.setBackgroundScope(context.Background(), "1", "disable", scope); err != nil {
					t.Fatal(err)
				}
				for _, command := range *commands {
					if strings.Contains(command, "[plugin claude remove") {
						t.Fatal("approved sibling lost companion", *commands)
					}
				}
			})
		}
		t.Run(scope+"/undo-failure", func(t *testing.T) {
			c, commands := backgroundFixture(t)
			original := c.command
			c.command = func(ctx context.Context, program string, args ...string) ([]byte, error) {
				if args[0] == "watch-permission" && args[2] == "disable" {
					return nil, errors.New("foreign settings")
				}
				return original(ctx, program, args...)
			}
			if _, err := c.setBackgroundScope(context.Background(), "1", "disable", scope); err == nil {
				t.Fatal("undo failure accepted")
			}
			for _, command := range *commands {
				if strings.Contains(command, "[plugin") {
					t.Fatal("failed undo removed companion", *commands)
				}
			}
		})
	}
}

// The person's press on the Claude page is the answer: Enable runs the
// command at once and raises no question. Only the Panel's own window, which
// holds the route key, reaches the route; a call without the key or with
// another key changes nothing.
func TestClaudeBackgroundEnableRunsOnPressWithoutQuestion(t *testing.T) {
	c, commands := backgroundFixture(t)
	defer c.close()
	p := &servicePanel{claudeConnections: c}
	mux := http.NewServeMux()
	const key = "panel-window-key"
	p.claudeBackgroundRoutes(mux, key)
	press := func(header string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/connections/claude/background", bytes.NewReader([]byte(`{"revision":"1","action":"enable"}`)))
		if header != "" {
			r.Header.Set("X-Panel-Key", header)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	for _, forged := range []string{"", "another-program-key"} {
		if w := press(forged); w.Code != http.StatusForbidden || len(*commands) != 0 {
			t.Fatalf("a call without the window's key reached the route: %d %v", w.Code, *commands)
		}
	}
	w := press(key)
	var result claudeBackgroundState
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.State != "owned" {
		t.Fatalf("the press: %d %s", w.Code, w.Body.String())
	}
	enabled := false
	for _, command := range *commands {
		enabled = enabled || strings.HasPrefix(command, "[watch-permission claude enable")
	}
	if !enabled {
		t.Fatalf("the press did not run the command: %v", *commands)
	}
}

// Enabling the Asks scope on a press names that scope to the command, and
// disabling it keeps the message companion the messages scope still needs.
func TestClaudeBackgroundAsksPressNamesItsScopeAndKeepsMessageCompanion(t *testing.T) {
	c, commands := backgroundFixture(t)
	defer c.close()
	if out, err := c.setBackgroundScope(context.Background(), "1", "enable", "asks"); err != nil || out.State != "owned" {
		t.Fatal(out, err)
	}
	found := false
	for _, command := range *commands {
		found = found || strings.HasPrefix(command, "[watch-permission claude enable") && strings.Contains(command, "--scope asks")
	}
	if !found {
		t.Fatal("Asks scope not explicit", *commands)
	}
	_, _ = c.command(context.Background(), "fixture", "watch-permission", "claude", "enable")
	*commands = nil
	if out, err := c.setBackgroundScope(context.Background(), "1", "disable", "asks"); err != nil || out.State != "disabled" {
		t.Fatal(out, err)
	}
	for _, command := range *commands {
		if strings.Contains(command, "[plugin claude remove") {
			t.Fatal("Asks disable removed message companion", *commands)
		}
	}
}

// keptHelperProgram is the fixture's kept helper, an absolute path on this
// system.
var keptHelperProgram = func() string {
	if runtime.GOOS == "windows" {
		return "C:/OA/kept.exe"
	}
	return "/OA/kept"
}()

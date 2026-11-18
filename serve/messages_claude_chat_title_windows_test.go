//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	facaderuntime "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A renamed Claude chat reaches the runtime's listed row through the helper's
// real start call, without waiting for a presence renewal.
func TestClaudeRenameReachesTheListedChat(t *testing.T) {
	folder := t.TempDir()
	raw := messagesGatewayImage(t)
	run, _ := messages1608Fixture(t)
	const (
		claudeApp = "oa-claude-integration"
		codexApp  = "oa-codex-integration"
	)
	helpers, programs := map[string]string{}, map[string]string{}
	for _, agent := range []struct{ name, title string }{{claudeApp, "Claude"}, {codexApp, "Codex"}} {
		helper := filepath.Join(folder, agent.name+".exe")
		if err := os.WriteFile(helper, raw, 0o700); err != nil {
			t.Fatal(err)
		}
		descriptor := wire.ApplicationDescriptor{Name: agent.name, Title: agent.title, Program: identity.NormalizeSubjectProgram(helper)}
		if got := run.d.register(run.ctx, run.f.panel, descriptor); got.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatal(agent.name, got)
		}
		agent1478Set(t, run, agent.name, "", true)
		answer(t, run.f, agent1478Question(t, run, agent.name).ID, "keep")
		agent1478Wait(t, run, agent.name, "enrolled")
		helpers[agent.name], programs[agent.name] = helper, descriptor.Program
	}
	run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	if err := run.d.refreshMessageParties(run.ctx); err != nil {
		t.Fatal(err)
	}
	policy := run.f.a.rights
	for _, action := range []string{ActionApplicationMessage, ActionApplicationAnnounce} {
		if err := policy.policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	for _, direction := range [][2]string{{claudeApp, codexApp}, {codexApp, claudeApp}} {
		if err := policy.policy.Set(rights.Subject{Account: policy.owner, Program: programs[direction[0]]}, ActionApplicationMessage, "app:"+direction[1], true); err != nil {
			t.Fatal(err)
		}
	}
	for _, agent := range []string{claudeApp, codexApp} {
		if err := policy.policy.Set(rights.Subject{Account: policy.owner, Program: programs[agent]}, ActionApplicationAnnounce, "app:"+agent, true); err != nil {
			t.Fatal(err)
		}
	}

	appEndpoint := fullEndpoint(t, "claude-rename-applications")
	apps, err := openApplicationsListener(appEndpoint, run.d, policy.owner, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	if apps.messages, err = openMessageStore(run.state, time.Now); err != nil {
		t.Fatal(err)
	}
	apps.messageRights = policy
	apps.v3 = &applicationV3Gateway{directory: run.d, policy: policy, epoch: run.d.epoch}
	apps.startApplicationSessions()
	opts := facaderuntime.Options{Endpoint: fullEndpoint(t, "claude-rename-runtime"), LogEndpoint: fullEndpoint(t, "claude-rename-log"), ConfigEndpoint: fullEndpoint(t, "claude-rename-config"), ConfigWithoutMachine: true, Sink: remoteTestSink(func(logstore.Record) error { return nil }), Applications: apps, ApplicationsEndpoint: appEndpoint}
	host, err := facaderuntime.Listen(opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := runtimeTestContext(t, run.ctx)
	done := make(chan error, 1)
	go func() { done <- host.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		host.Close()
		apps.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})

	project, claudeConfig := t.TempDir(), t.TempDir()
	claude := &directionGateway{name: "claude", application: claudeApp, chat: "11111111-1111-4111-8111-000000000020", title: "Old Claude chat"}
	codex := &directionGateway{name: "codex", application: codexApp, chat: "22222222-2222-4222-8222-000000000010"}
	gateways := []*directionGateway{claude, codex}
	for _, g := range gateways {
		config, err := json.Marshal(struct {
			Endpoint, State, Application, Context string
			Server                                listen.ServerExpectation
			ChatServer                            bool
		}{opts.Endpoint, t.TempDir(), g.application, "claude-rename-" + g.name, runtimeExpectation(t), true})
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, helpers[g.application], "-test.run=^TestAgentStartGatewayFixture$", "-test.count=1")
		cmd.Env = append(os.Environ(), "OA_RECEIVER_START_GATEWAY_FIXTURE="+string(config))
		if g.application == claudeApp {
			cmd.Dir = project
			cmd.Env = append(cmd.Env, "CLAUDE_CODE_SESSION_ID="+g.chat, "CLAUDE_CONFIG_DIR="+claudeConfig)
		} else {
			g.meta = mcp.Meta{"threadId": g.chat}
		}
		g.diagnostics = new(bytes.Buffer)
		cmd.Stderr = g.diagnostics
		g.session, err = mcp.NewClient(&mcp.Implementation{Name: "claude-rename-host-" + g.name, Version: "fixture"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
		if err != nil {
			t.Fatal("gateway connection", g.name, err, g.diagnostics.String())
		}
		t.Cleanup(func() { g.session.Close() })
	}
	for _, g := range gateways {
		if g.application == claudeApp {
			g.start(t, ctx, "oa_claude_session_start", map[string]any{"chat_title": g.title,
				"launch": map[string]any{"cwd": project, "origin": "desktop", "mode": "default"}})
		} else {
			g.start(t, ctx, "oa_codex_session_start", map[string]any{})
		}
		for deadline := testWaitDeadline(t); g.context == ""; {
			run.d.mu.Lock()
			if run.d.nativeInboxes != nil {
				for _, row := range run.d.nativeInboxes.rows {
					if row.application == g.application && row.chatID == g.chat && !row.sourceOnly && run.d.receivingNativeInboxLocked(*row) {
						g.context = row.context
					}
				}
			}
			run.d.mu.Unlock()
			if g.context != "" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("receiving chat inbox never opened", g.name, g.diagnostics.String())
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	listedTitle := func() string {
		t.Helper()
		result := codex.call(t, ctx, "oa_messages_inboxes_list", map[string]any{})
		encoded, _ := json.Marshal(result)
		var page struct {
			Inboxes []struct {
				Program   string `json:"program"`
				Context   string `json:"context"`
				ChatTitle string `json:"chat_title"`
			} `json:"inboxes"`
		}
		if err := json.Unmarshal(encoded, &page); err != nil {
			t.Fatal("listing", string(encoded), err)
		}
		for _, row := range page.Inboxes {
			if row.Program == "app:"+claudeApp && row.Context == claude.context {
				return row.ChatTitle
			}
		}
		return ""
	}
	for deadline := testWaitDeadline(t); ; {
		if got := listedTitle(); got == claude.title {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("initial Claude listed title %q, want %q", got, claude.title)
		}
		time.Sleep(50 * time.Millisecond)
	}
	const renamed = "Open Abstractions"
	out, err := claude.session.CallTool(ctx, &mcp.CallToolParams{Name: "oa_claude_session_start", Arguments: map[string]any{
		"chat_title": renamed, "launch": map[string]any{"cwd": project, "origin": "desktop", "mode": "default"}}})
	if err != nil {
		t.Fatal("claude rename call", err, claude.diagnostics.String())
	}
	var answer map[string]string
	if err := json.Unmarshal([]byte(directionToolText(out)), &answer); err != nil || out.IsError || answer["outcome"] != "observed" || answer["context"] != claude.context {
		t.Fatal("claude rename", answer, out, err, claude.diagnostics.String())
	}
	for deadline := testWaitDeadline(t); ; {
		if got := listedTitle(); got == renamed {
			return
		} else if time.Now().After(deadline) {
			t.Fatalf("Claude listed title %q, want %q", got, renamed)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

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

// TestMessagesClaudeReachesTheNamedOpenCodeChat: one Claude chat and two
// OpenCode chats run as actual gateway processes against the runtime. Each
// OpenCode chat binds itself as OpenCode's plugin does and reads with the
// plugin's calls: oa_messages_watch shows the wake, oa_messages_read reads
// and oa_messages_reply answers. A send naming no chat lists both chats and
// delivers nothing. A send naming "Reports" reaches that chat; "Pictures"
// receives nothing. After "Pictures" closes, a send naming no chat still
// lists it, after Reports, the chat that exchanged a message with Claude.
// Reports then answers, and Claude reads the answer.
func TestMessagesClaudeReachesTheNamedOpenCodeChat(t *testing.T) {
	folder := t.TempDir()
	raw := messagesGatewayImage(t)
	run, _ := messages1608Fixture(t)
	const opencodeApp = "oa-opencode-integration"
	helpers := map[string]string{}
	programs := map[string]string{}
	for _, agent := range []struct{ name, title string }{{routingClaude, "Claude"}, {opencodeApp, "OpenCode"}} {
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
	if err := policy.policy.RegisterAction(ActionApplicationMessage); err != nil {
		t.Fatal(err)
	}
	for sender, receiver := range map[string]string{routingClaude: opencodeApp, opencodeApp: routingClaude} {
		if err := policy.policy.Set(rights.Subject{Account: policy.owner, Program: programs[sender]}, ActionApplicationMessage, "app:"+receiver, true); err != nil {
			t.Fatal(err)
		}
	}
	appEndpoint := fullEndpoint(t, "ocroute-applications")
	apps, err := listenApplications(appEndpoint, run.d, policy.owner, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	if apps.messages, err = openMessageStore(run.state, time.Now); err != nil {
		t.Fatal(err)
	}
	apps.messageRights = policy
	opts := facaderuntime.Options{Endpoint: fullEndpoint(t, "ocroute-runtime"), LogEndpoint: fullEndpoint(t, "ocroute-log"), ConfigEndpoint: fullEndpoint(t, "ocroute-config"), ConfigWithoutMachine: true, Sink: remoteTestSink(func(logstore.Record) error { return nil }), Applications: apps, ApplicationsEndpoint: appEndpoint}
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

	claude := &directionGateway{name: "claude", application: routingClaude, chat: "11111111-1111-4111-8111-0000000000c1", title: "Plan"}
	pictures := &directionGateway{name: "pictures", application: opencodeApp, chat: "ses_route_pictures", title: "Pictures"}
	reports := &directionGateway{name: "reports", application: opencodeApp, chat: "ses_route_reports", title: "Reports"}
	gateways := []*directionGateway{claude, pictures, reports}
	for _, g := range gateways {
		config, err := json.Marshal(struct {
			Endpoint, State, Application, Context string
			Server                                listen.ServerExpectation
			ChatServer                            bool
		}{opts.Endpoint, t.TempDir(), g.application, "ocroute-" + g.name, runtimeExpectation(t), true})
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, helpers[g.application], "-test.run=^TestAgentStartGatewayFixture$", "-test.count=1")
		cmd.Env = append(os.Environ(), "OA_RECEIVER_START_GATEWAY_FIXTURE="+string(config), "CLAUDE_CODE_SESSION_ID="+g.chat, "CLAUDE_CONFIG_DIR="+t.TempDir())
		g.meta = mcp.Meta{"threadId": g.chat, "chatTitle": g.title}
		g.diagnostics = new(bytes.Buffer)
		cmd.Stderr = g.diagnostics
		g.session, err = mcp.NewClient(&mcp.Implementation{Name: "ocroute-host-" + g.name, Version: "fixture"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
		if err != nil {
			t.Fatal("gateway connection", g.name, err, g.diagnostics.String())
		}
		session := g.session
		t.Cleanup(func() { session.Close() })
	}
	for _, g := range gateways {
		g.start(t, ctx, "oa_chat_start", map[string]any{"chat_title": g.title})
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

	woken := func(g *directionGateway) {
		t.Helper()
		for deadline := testWaitDeadline(t); ; {
			watch := g.call(t, ctx, "oa_messages_watch", map[string]any{"wait_ms": 0})
			if wake, _ := watch["wake"].(string); wake != "" {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("no wake", g.name, watch, g.diagnostics.String())
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	read := func(g *directionGateway) []directionMessage {
		t.Helper()
		encoded, _ := json.Marshal(g.call(t, ctx, "oa_messages_read", map[string]any{}))
		var page struct {
			Outcome  string             `json:"outcome"`
			Messages []directionMessage `json:"messages"`
		}
		if err := json.Unmarshal(encoded, &page); err != nil || page.Outcome != "page" {
			t.Fatal("read", g.name, string(encoded), err)
		}
		return page.Messages
	}
	choices := func(result map[string]any) []string {
		t.Helper()
		listed, _ := result["choices"].([]any)
		var contexts []string
		for _, choice := range listed {
			row, _ := choice.(map[string]any)
			name, _ := row["Context"].(string)
			reach, _ := row["Reach"].(string)
			contexts = append(contexts, name+" "+reach)
		}
		return contexts
	}

	const question = "Which report covers December?"
	unnamed := claude.call(t, ctx, "oa_messages_send", map[string]any{"receiver": "OpenCode", "kind": "question", "body": question, "idempotency_key": "ocroute-unnamed"})
	if listed := choices(unnamed); unnamed["outcome"] != "chat_required" || len(listed) != 2 {
		t.Fatal("a send naming no chat did not list both OpenCode chats", unnamed)
	}
	sent := claude.call(t, ctx, "oa_messages_send", map[string]any{"receiver": "OpenCode", "context": reports.context, "kind": "question", "body": question, "idempotency_key": "ocroute-named"})
	if sent["outcome"] != "sent" || sent["context"] != reports.context || sent["chat_title"] != "Reports" {
		t.Fatal("a send naming Reports did not reach it", sent)
	}
	woken(reports)
	got := read(reports)
	if len(got) != 1 || got[0].Body != question || got[0].Header.From != "app:"+routingClaude {
		t.Fatal("Reports read", got, reports.diagnostics.String())
	}
	if other := read(pictures); len(other) != 0 {
		t.Fatal("Pictures received the message for Reports", other)
	}
	// Pictures closes. It stays among the choices, after Reports, the chat
	// that exchanged a message with Claude.
	closedContext := pictures.context
	pictures.session.Close()
	for deadline := testWaitDeadline(t); ; {
		open := false
		run.d.mu.Lock()
		for _, row := range run.d.nativeInboxes.rows {
			open = open || row.context == closedContext && !row.sourceOnly && run.d.receivingNativeInboxLocked(*row)
		}
		run.d.mu.Unlock()
		if !open {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Pictures stayed open after its gateway ended")
		}
		time.Sleep(50 * time.Millisecond)
	}
	again := claude.call(t, ctx, "oa_messages_send", map[string]any{"receiver": "OpenCode", "kind": "note", "body": "One more thing.", "idempotency_key": "ocroute-after-close"})
	listed := choices(again)
	if again["outcome"] != "chat_required" || len(listed) != 2 || listed[0] != reports.context+" open" || listed[1] != closedContext+" queued" {
		t.Fatal("choices after Pictures closed", again)
	}
	const reply = "The December report is the third one."
	if replied := reports.call(t, ctx, "oa_messages_reply", map[string]any{"message_id": got[0].Header.MessageID, "body": reply}); replied["outcome"] != "sent" {
		t.Fatal("Reports reply", replied)
	}
	woken(claude)
	answered := false
	for _, m := range read(claude) {
		answered = answered || m.Body == reply && m.Header.From == "app:"+opencodeApp
	}
	if !answered {
		t.Fatal("Claude did not read the answer from Reports")
	}
}

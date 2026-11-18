//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	facaderuntime "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"golang.org/x/sys/windows"
)

// The 2026-11-01 report that two Claude sessions could not reach each other, end to end: two
// Claude chats and one Codex and one OpenCode session run as actual gateway
// processes against the runtime. Each chat's receiving inbox opens when its
// host binds the chat at session start, so a receiver's first model tool call
// is the oa_messages_wait that reads the note.
// Claude ↔ Claude is the same-app direction (ruling 2026-11-09): offered in
// needs_permission until the person grants app:oa-claude-integration →
// app:oa-claude-integration, then each chat lists and reaches the other. The
// six cross-program directions each deliver one note.
func TestMessagesAgentDirectionsThroughGatewayProcesses(t *testing.T) {
	sameAppOn(t)
	folder := t.TempDir()
	raw := messagesGatewayImage(t)
	run, _ := messages1608Fixture(t)
	const (
		claudeApp   = routingClaude
		codexApp    = "oa-codex-integration"
		opencodeApp = "oa-opencode-integration"
	)
	helpers := map[string]string{}
	programs := map[string]string{}
	// The sessions' cleanups close the helpers first.
	t.Cleanup(func() {
		for _, name := range []string{claudeApp, codexApp, opencodeApp} {
			if helper := helpers[name]; helper != "" {
				removeHelperImage(t, helper)
			}
		}
	})
	for _, agent := range []struct{ name, title string }{{claudeApp, "Claude"}, {codexApp, "Codex"}, {opencodeApp, "OpenCode"}} {
		// One image per app, so each app is its own program.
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
	// The person allowed every cross-program direction; the same-app
	// direction is granted inside claude_to_claude.
	for sender := range programs {
		for receiver := range programs {
			if sender == receiver {
				continue
			}
			if err := policy.policy.Set(rights.Subject{Account: policy.owner, Program: programs[sender]}, ActionApplicationMessage, "app:"+receiver, true); err != nil {
				t.Fatal(err)
			}
		}
	}

	appEndpoint := fullEndpoint(t, "directions-applications")
	apps, err := listenApplications(appEndpoint, run.d, policy.owner, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	if apps.messages, err = openMessageStore(run.state, time.Now); err != nil {
		t.Fatal(err)
	}
	apps.messageRights = policy
	opts := facaderuntime.Options{Endpoint: fullEndpoint(t, "directions-runtime"), LogEndpoint: fullEndpoint(t, "directions-log"), ConfigEndpoint: fullEndpoint(t, "directions-config"), ConfigWithoutMachine: true, Sink: remoteTestSink(func(logstore.Record) error { return nil }), Applications: apps, ApplicationsEndpoint: appEndpoint}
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

	// Each session is the actual gateway process serving the dedicated chat
	// server of its program. Its host binds the chat as the shipped
	// integrations do: Claude's plugin hook calls oa_claude_session_start with
	// the session ID and launch folder, the OpenCode stand-in plug sends its
	// session as request metadata on oa_chat_start, and the Codex host sends
	// the thread ID as request metadata. Both Claude chats
	// run in one project folder.
	project := t.TempDir()
	claudeConfig := t.TempDir()
	systemDirectory, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(systemDirectory, "cmd.exe")
	gateways := map[string]*directionGateway{
		"claude_a": {application: claudeApp, chat: "11111111-1111-4111-8111-00000000000a", title: "Chat A"},
		"claude_b": {application: claudeApp, chat: "11111111-1111-4111-8111-00000000000b", title: "Chat B"},
		"codex":    {application: codexApp, chat: "22222222-2222-4222-8222-000000000001"},
		"opencode": {application: opencodeApp, chat: "ses_directions_opencode", title: "OpenCode chat"},
	}
	order := []string{"claude_a", "claude_b", "codex", "opencode"}
	for _, name := range order {
		g := gateways[name]
		g.name = name
		config, err := json.Marshal(struct {
			Endpoint, State, Application, Context string
			Server                                listen.ServerExpectation
			ChatServer                            bool
		}{opts.Endpoint, t.TempDir(), g.application, "directions-" + strings.ReplaceAll(name, "_", "-"), runtimeExpectation(t), true})
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, helpers[g.application], "-test.run=^TestAgentStartGatewayFixture$", "-test.count=1")
		if name == "claude_a" {
			// The signed Windows launcher keeps the inherited stdio handles
			// open until its helper exits.
			cmd = exec.CommandContext(ctx, launcher)
			cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CmdLine: fmt.Sprintf(`"%s" /D /S /C ""%%OA_CLAUDE_TEST_HELPER%%" -test.run=TestAgentStartGatewayFixture -test.count=1"`, launcher)}
		}
		cmd.Env = append(os.Environ(), "OA_RECEIVER_START_GATEWAY_FIXTURE="+string(config))
		if name == "claude_a" {
			cmd.Env = append(cmd.Env, "OA_CLAUDE_TEST_HELPER="+helpers[g.application])
		}
		switch g.application {
		case claudeApp:
			cmd.Dir = project
			cmd.Env = append(cmd.Env, "CLAUDE_CODE_SESSION_ID="+g.chat, "CLAUDE_CONFIG_DIR="+claudeConfig)
		case opencodeApp:
			g.meta = mcp.Meta{"threadId": g.chat, "chatTitle": g.title}
		case codexApp:
			g.meta = mcp.Meta{"threadId": g.chat}
		}
		g.diagnostics = new(bytes.Buffer)
		cmd.Stderr = g.diagnostics
		g.session, err = mcp.NewClient(&mcp.Implementation{Name: "directions-host-" + name, Version: "fixture"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
		if err != nil {
			t.Fatal("gateway connection", name, err, g.diagnostics.String())
		}
		t.Cleanup(func() { g.session.Close() })
	}
	for _, name := range order {
		g := gateways[name]
		switch g.application {
		case claudeApp:
			g.start(t, ctx, "oa_claude_session_start", map[string]any{"chat_title": g.title, "launch": map[string]any{"cwd": project, "origin": "desktop", "mode": "default"}})
		case opencodeApp:
			g.start(t, ctx, "oa_chat_start", map[string]any{})
		case codexApp:
			g.start(t, ctx, "oa_chat_start", map[string]any{})
		}
		// The bound chat's receiving inbox is open and listed as live.
		var peerPin *identity.Binding
		for deadline := testWaitDeadline(t); g.context == ""; {
			run.d.mu.Lock()
			if run.d.nativeInboxes != nil {
				for _, row := range run.d.nativeInboxes.rows {
					if row.application == g.application && row.chatID == g.chat && !row.sourceOnly && run.d.receivingNativeInboxLocked(*row) {
						g.context = row.context
						peerPin = row.pin
					}
				}
			}
			run.d.mu.Unlock()
			if g.context != "" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("receiving chat inbox never opened", name, g.diagnostics.String())
			}
			time.Sleep(50 * time.Millisecond)
		}
		if !messageCanonicalChatContext(g.context) {
			t.Fatal("receiving context", name, g.context)
		}
		if name == "claude_a" {
			if peerPin == nil {
				t.Fatal("receiving inbox has no native process binding")
			}
			child, err := peerPin.Peer()
			if err != nil {
				t.Fatal(err)
			}
			parent, err := identity.LauncherOf(child, nil)
			if err != nil {
				t.Fatal(err)
			}
			image, _ := parent.Path.Get()
			code, _ := parent.Code.Get()
			if !identity.SameSubjectProgram(image, launcher) || !code.Trusted {
				t.Fatal("receiving helper lacked its expected signed launcher", image, code)
			}
		}
	}

	notes := 0
	deliver := func(t *testing.T, sender, receiver *directionGateway, receiverName string) {
		t.Helper()
		notes++
		body := fmt.Sprintf("Note %d from %s to %s.", notes, sender.name, receiver.name)
		sent := sender.call(t, ctx, "oa_messages_send", map[string]any{"receiver": receiverName, "context": receiver.context, "kind": "note", "body": body, "idempotency_key": fmt.Sprintf("directions-%d", notes)})
		if sent["outcome"] != "sent" || sent["context"] != receiver.context {
			// Prepare sends nothing; its answer names the refusal.
			prepared := sender.call(t, ctx, "oa_messages_prepare", map[string]any{"receiver": receiverName, "context": receiver.context, "kind": "note", "body": body})
			t.Fatal("send", sender.name, "to", receiver.name, sent, "prepare:", prepared)
		}
		got := receiver.read(t, ctx)
		if len(got) != 1 || got[0].Body != body || got[0].Header.From != "app:"+sender.application {
			t.Fatal("delivered to", receiver.name, got, receiver.diagnostics.String())
		}
	}

	t.Run("claude_to_claude", func(t *testing.T) {
		a, b := gateways["claude_a"], gateways["claude_b"]
		// Before the person allows Claude → Claude, A is offered the grant.
		before := a.list(t, ctx)
		if !before.needs("app:" + claudeApp) {
			t.Fatal("the same-app direction is not offered before its grant", before)
		}
		if before.reaches("app:"+claudeApp, b.context) {
			t.Fatal("chat B listed before the same-app grant", before)
		}
		if err := policy.policy.Set(rights.Subject{Account: policy.owner, Program: programs[claudeApp]}, ActionApplicationMessage, "app:"+claudeApp, true); err != nil {
			t.Fatal(err)
		}
		after := a.list(t, ctx)
		if after.needs("app:"+claudeApp) || !after.reaches("app:"+claudeApp, b.context) {
			t.Fatal("chat A does not list chat B after the grant", after)
		}
		// B's model has called no tool: its first call is the wait that reads
		// A's note. Only B's host made its session-start call.
		deliver(t, a, b, "Claude")
		if listed := b.list(t, ctx); listed.needs("app:"+claudeApp) || !listed.reaches("app:"+claudeApp, a.context) {
			t.Fatal("chat B does not list chat A", listed)
		}
		deliver(t, b, a, "Claude")
		for _, pair := range [][2]*directionGateway{{a, b}, {b, a}} {
			if listed := pair[0].list(t, ctx); !listed.has("app:"+claudeApp, pair[1].context) {
				t.Fatal(pair[0].name, "does not list its thread with", pair[1].name, listed)
			}
		}
	})
	// Codex sends both of its notes before it reads one. Its receiver
	// queues a wake for each incoming note, and a Codex read while that
	// pointer is held starts the pointer's reply-only turn (S5 ruling
	// 2026-11-22): a send to a third program in that turn is refused. The
	// pointer is queued concurrently with the receiver's read, so a read
	// first would make the Codex to OpenCode direction depend on timing.
	for _, direction := range []struct{ sender, receiver, receiverName string }{
		{"codex", "claude_a", "Claude"},
		{"codex", "opencode", "OpenCode"},
		{"claude_a", "codex", "Codex"},
		{"opencode", "codex", "Codex"},
		{"claude_a", "opencode", "OpenCode"},
		{"opencode", "claude_a", "Claude"},
	} {
		sender, receiver := gateways[direction.sender], gateways[direction.receiver]
		name := fmt.Sprintf("%s_to_%s", sender.applicationWord(), receiver.applicationWord())
		t.Run(name, func(t *testing.T) { deliver(t, sender, receiver, direction.receiverName) })
	}
}

// directionGateway is one actual gateway process: one agent session.
type directionGateway struct {
	name, application, context string
	// chat is the host's session or thread ID; title its chat title.
	chat, title string
	// meta is the host request metadata every call carries (Codex's thread).
	meta        mcp.Meta
	session     *mcp.ClientSession
	diagnostics *bytes.Buffer
	cursor      string
}

// start makes the host's session-start call until the chat is observed.
func (g *directionGateway) start(t *testing.T, ctx context.Context, tool string, args map[string]any) {
	t.Helper()
	for deadline := testWaitDeadline(t); ; {
		call, cancel := context.WithDeadline(ctx, testWaitDeadline(t))
		out, err := g.session.CallTool(call, &mcp.CallToolParams{Name: tool, Arguments: args, Meta: g.meta})
		cancel()
		var answer struct {
			Outcome string `json:"outcome"`
		}
		if err == nil && len(out.Content) != 0 {
			if text, ok := out.Content[0].(*mcp.TextContent); ok {
				_ = json.Unmarshal([]byte(text.Text), &answer)
			}
		}
		if err == nil && !out.IsError && answer.Outcome == "observed" {
			return
		}
		if err == nil && answer.Outcome == "refused" || err != nil && strings.Contains(err.Error(), "unknown tool") {
			// A refusal or a missing tool is definite.
			t.Fatal(tool, "refused", g.name, answer, err, g.diagnostics.String())
		}
		if time.Now().After(deadline) {
			t.Fatal(tool, g.name, answer, out, err, g.diagnostics.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (g *directionGateway) applicationWord() string {
	switch g.application {
	case routingClaude:
		return "claude"
	case "oa-codex-integration":
		return "codex"
	default:
		return "opencode"
	}
}

// call answers the tool's structured result once the gateway admits tools.
func (g *directionGateway) call(t *testing.T, ctx context.Context, tool string, args map[string]any) map[string]any {
	t.Helper()
	for deadline := testWaitDeadline(t); ; {
		call, cancel := context.WithDeadline(ctx, testWaitDeadline(t))
		out, err := g.session.CallTool(call, &mcp.CallToolParams{Name: tool, Arguments: args, Meta: g.meta})
		hung := call.Err() != nil
		cancel()
		if hung {
			t.Fatal(tool, "did not answer", g.name, err, g.diagnostics.String())
		}
		var result map[string]any
		if err == nil && !out.IsError && out.StructuredContent != nil {
			encoded, _ := json.Marshal(out.StructuredContent)
			if json.Unmarshal(encoded, &result) == nil && result["outcome"] != "unavailable" && result["outcome"] != "unknown" {
				return result
			}
		}
		if err == nil && out.IsError && !directionRetryable(out) {
			// A refusal is definite: retrying it only runs out the test's
			// deadline.
			t.Fatal(tool, "refused", g.name, directionToolText(out), g.diagnostics.String())
		}
		if time.Now().After(deadline) {
			t.Fatal(tool, g.name, result, out, err, g.diagnostics.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// directionRetryable reports a tool error that names a passing state: the
// unavailable or unknown outcome a gateway answers until it admits tools.
func directionRetryable(out *mcp.CallToolResult) bool {
	var answer struct {
		Outcome string `json:"outcome"`
	}
	if out.StructuredContent != nil {
		encoded, _ := json.Marshal(out.StructuredContent)
		_ = json.Unmarshal(encoded, &answer)
	} else {
		_ = json.Unmarshal([]byte(directionToolText(out)), &answer)
	}
	return answer.Outcome == "unavailable" || answer.Outcome == "unknown"
}

func directionToolText(out *mcp.CallToolResult) string {
	if len(out.Content) != 0 {
		if text, ok := out.Content[0].(*mcp.TextContent); ok {
			return text.Text
		}
	}
	return ""
}

type directionListing struct {
	Outcome string `json:"outcome"`
	Inboxes []struct {
		Program string `json:"program"`
		Context string `json:"context"`
		Mine    *bool  `json:"mine"`
	} `json:"inboxes"`
	OtherChats []struct {
		Program string `json:"program"`
		Chats   int    `json:"chats"`
	} `json:"other_chats"`
	NeedsPermission []struct {
		Program string `json:"program"`
	} `json:"needs_permission"`
}

func (g *directionGateway) list(t *testing.T, ctx context.Context) directionListing {
	t.Helper()
	result := g.call(t, ctx, "oa_messages_inboxes_list", map[string]any{})
	encoded, _ := json.Marshal(result)
	var page directionListing
	if err := json.Unmarshal(encoded, &page); err != nil || page.Outcome != "page" {
		t.Fatal("listing", g.name, string(encoded), err)
	}
	return page
}

func (p directionListing) needs(program string) bool {
	for _, row := range p.NeedsPermission {
		if row.Program == program {
			return true
		}
	}
	return false
}

// has reports the chat as a listed inbox row other than the caller's own.
func (p directionListing) has(program, contextName string) bool {
	for _, row := range p.Inboxes {
		if row.Program == program && row.Context == contextName && (row.Mine == nil || !*row.Mine) {
			return true
		}
	}
	return false
}

// reaches reports the chat as listed or counted among the program's other
// chats (architect ruling 2026-11-12: the listing counts chats with no
// thread).
func (p directionListing) reaches(program, contextName string) bool {
	if p.has(program, contextName) {
		return true
	}
	for _, row := range p.OtherChats {
		if row.Program == program && row.Chats > 0 {
			return true
		}
	}
	return false
}

type directionMessage struct {
	Header struct {
		MessageID string `json:"message_id"`
		From      string `json:"from"`
	} `json:"header"`
	Body string `json:"body"`
}

// read is the receiver's oa_messages_wait: it returns the first page that
// carries new messages and acknowledges it with the next read.
func (g *directionGateway) read(t *testing.T, ctx context.Context) []directionMessage {
	t.Helper()
	for deadline := testWaitDeadline(t); ; {
		args := map[string]any{"wait_ms": 2000}
		if g.cursor != "" {
			args["after"] = g.cursor
		}
		result := g.call(t, ctx, "oa_messages_wait", args)
		encoded, _ := json.Marshal(result)
		var page struct {
			Outcome  string             `json:"outcome"`
			Cursor   string             `json:"cursor"`
			Messages []directionMessage `json:"messages"`
		}
		if err := json.Unmarshal(encoded, &page); err != nil || page.Outcome != "page" {
			t.Fatal("wait", g.name, string(encoded), err)
		}
		if page.Cursor != "" {
			g.cursor = page.Cursor
		}
		if len(page.Messages) != 0 {
			return page.Messages
		}
		if time.Now().After(deadline) {
			t.Fatal("no message arrived", g.name, g.diagnostics.String())
		}
	}
}

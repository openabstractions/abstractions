//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	facaderuntime "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A renamed OpenCode chat reaches the runtime's listed row and the words of
// the person's full-tools popup, through the helper's real start call.
func TestOpenCodeRenameReachesTheListedChatAndPopupWords(t *testing.T) {
	folder := t.TempDir()
	raw := messagesGatewayImage(t)
	run, _ := messages1608Fixture(t)
	const (
		codexApp    = "oa-codex-integration"
		opencodeApp = "oa-opencode-integration"
		adapterKey  = "0123456789abcdef0123456789abcdef"
		oldTitle    = "New session - 2026-12-18T23:22:51.934Z"
		newTitle    = "Agent 1"
	)
	// The stand-in is a plug whose chats are its calls' threads; no box
	// launches them.
	savedBoxOf := catalogueBoxOf
	catalogueBoxOf = func(helper string) (string, bool) {
		if helper == opencodeApp {
			return "", false
		}
		return savedBoxOf(helper)
	}
	t.Cleanup(func() { catalogueBoxOf = savedBoxOf })
	helpers := map[string]string{}
	programs := map[string]string{}
	for _, agent := range []struct{ name, title string }{{codexApp, "Codex"}, {opencodeApp, "OpenCode"}} {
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
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	policy.policy.Definitions = catalog
	for _, action := range []string{ActionApplicationMessage, ActionApplicationAnnounce, grants.ApplicationMessageFullToolsAction} {
		if err := policy.policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	for sender, receiver := range map[string]string{codexApp: opencodeApp, opencodeApp: codexApp} {
		if err := policy.policy.Set(rights.Subject{Account: policy.owner, Program: programs[sender]}, ActionApplicationMessage, "app:"+receiver, true); err != nil {
			t.Fatal(err)
		}
	}
	for _, agent := range []string{codexApp, opencodeApp} {
		if err := policy.policy.Set(rights.Subject{Account: policy.owner, Program: programs[agent]}, ActionApplicationAnnounce, "app:"+agent, true); err != nil {
			t.Fatal(err)
		}
	}

	appEndpoint := fullEndpoint(t, "rename-applications")
	apps, err := openApplicationsListener(appEndpoint, run.d, policy.owner, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	if apps.messages, err = openMessageStore(run.state, time.Now); err != nil {
		t.Fatal(err)
	}
	apps.messageRights = policy
	apps.v3 = &applicationV3Gateway{directory: run.d, policy: policy, epoch: run.d.epoch}
	askRuntime, book := run.f.a, run.f.a.book
	ctx, cancel := runtimeTestContext(t, run.ctx)
	apps.messageNotices = askRuntime
	apps.ctx = ctx
	apps.startApplicationSessions()
	opts := facaderuntime.Options{Endpoint: fullEndpoint(t, "rename-runtime"), LogEndpoint: fullEndpoint(t, "rename-log"), ConfigEndpoint: fullEndpoint(t, "rename-config"), ConfigWithoutMachine: true, Sink: remoteTestSink(func(logstore.Record) error { return nil }), Applications: apps, ApplicationsEndpoint: appEndpoint}
	host, err := facaderuntime.Listen(opts)
	if err != nil {
		t.Fatal(err)
	}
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

	codex := &directionGateway{name: "codex", application: codexApp, chat: "22222222-2222-4222-8222-000000000010"}
	opencode := &directionGateway{name: "opencode", application: opencodeApp, chat: "ses_rename_opencode", title: oldTitle}
	gateways := []*directionGateway{codex, opencode}
	for _, g := range gateways {
		config, err := json.Marshal(struct {
			Endpoint, State, Application, Context string
			Server                                listen.ServerExpectation
			ChatServer                            bool
			PlugWithoutOpenTurns                  bool
		}{opts.Endpoint, t.TempDir(), g.application, "rename-" + g.name, runtimeExpectation(t), true, g.application == opencodeApp})
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, helpers[g.application], "-test.run=^TestAgentStartGatewayFixture$", "-test.count=1")
		cmd.Env = append(os.Environ(), "OA_RECEIVER_START_GATEWAY_FIXTURE="+string(config))
		if g.application == opencodeApp {
			g.meta = mcp.Meta{"threadId": g.chat, "chatTitle": g.title}
		} else {
			g.meta = mcp.Meta{"threadId": g.chat}
		}
		g.diagnostics = new(bytes.Buffer)
		cmd.Stderr = g.diagnostics
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			stdin.Close()
			//unchecked: the helper ends when its input closes or the test's context ends
			_ = cmd.Wait()
		})
		// The helper's protocol output is kept, so a line that is no protocol
		// message shows in the failure.
		output := new(bytes.Buffer)
		g.session, err = mcp.NewClient(&mcp.Implementation{Name: "rename-host-" + g.name, Version: "fixture"}, nil).Connect(ctx, &mcp.IOTransport{Reader: io.NopCloser(io.TeeReader(stdout, output)), Writer: stdin}, nil)
		if err != nil {
			t.Fatal("gateway connection", g.name, err, "\nhelper output:\n"+output.String()+"\nhelper stderr:\n"+g.diagnostics.String())
		}
		t.Cleanup(func() { g.session.Close() })
	}
	for _, g := range gateways {
		if g.application == opencodeApp {
			g.start(t, ctx, "oa_chat_start", map[string]any{"adapter_key": adapterKey})
		} else {
			g.start(t, ctx, "oa_chat_start", map[string]any{})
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
		result := opencode.call(t, ctx, "oa_messages_inboxes_list", map[string]any{})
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
			if row.Program == "app:"+opencodeApp && row.Context == opencode.context {
				return row.ChatTitle
			}
		}
		return ""
	}
	for deadline := testWaitDeadline(t); ; {
		if got := listedTitle(); got == oldTitle {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("initial listed title %q, want %q", got, oldTitle)
		}
		time.Sleep(50 * time.Millisecond)
	}

	renameTo := func(t *testing.T, title string) {
		t.Helper()
		// The host names the chat's current title on every call.
		opencode.meta = mcp.Meta{"threadId": opencode.chat, "chatTitle": title}
		out, err := opencode.session.CallTool(ctx, &mcp.CallToolParams{Meta: opencode.meta, Name: "oa_chat_start", Arguments: map[string]any{"chat_title": title}})
		if err != nil {
			t.Fatal("rename call", err, opencode.diagnostics.String())
		}
		var answer map[string]string
		if err := json.Unmarshal([]byte(directionToolText(out)), &answer); err != nil || out.IsError || answer["outcome"] != "observed" || answer["context"] != opencode.context {
			t.Fatal("rename", answer, out, err, opencode.diagnostics.String())
		}
	}
	renameTo(t, newTitle)

	t.Run("listed chat", func(t *testing.T) {
		for deadline := testWaitDeadline(t); ; {
			if got := listedTitle(); got == newTitle {
				return
			} else if time.Now().After(deadline) {
				t.Fatalf("listed title %q, want %q", got, newTitle)
			}
			time.Sleep(50 * time.Millisecond)
		}
	})
	sent := codex.call(t, ctx, "oa_messages_send", map[string]any{"receiver": "OpenCode", "context": opencode.context, "kind": "question", "body": "Which port does the build use?", "idempotency_key": "rename-popup-1"})
	if sent["outcome"] != "sent" {
		t.Fatal("send", sent, codex.diagnostics.String())
	}
	var wake string
	for deadline := testWaitDeadline(t); wake == ""; {
		watch := opencode.call(t, ctx, "oa_messages_watch", map[string]any{"wait_ms": 0})
		wake, _ = watch["wake"].(string)
		if time.Now().After(deadline) {
			t.Fatal("no wake", watch, opencode.diagnostics.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	reserved := opencode.call(t, ctx, "oa_messages_watch", map[string]any{"wait_ms": 0, "reserve_wake": wake, "adapter_key": adapterKey})
	ticket, _ := reserved["wake_ticket"].(string)
	if ticket == "" {
		t.Fatal("no wake ticket", reserved, opencode.diagnostics.String())
	}
	if read := opencode.call(t, ctx, "oa_messages_read", map[string]any{"wake_ticket": ticket}); read["outcome"] != "page" {
		t.Fatal("read", read, opencode.diagnostics.String())
	}

	t.Run("popup words", func(t *testing.T) {
		requested := opencode.call(t, ctx, "oa_messages_request_full_tools", map[string]any{})
		if requested["outcome"] != "pending" {
			t.Fatal("full tools request", requested, opencode.diagnostics.String())
		}
		id, _ := requested["question"].(string)
		record, found, err := book.ApplicationRecord(id)
		if err != nil || !found {
			t.Fatal("question record", id, found, err)
		}
		if !identity.SameSubjectProgram(record.AskerProgram, programs[opencodeApp]) || record.Permission == nil || !strings.HasPrefix(record.Permission.Targets[0].Resource, "app:"+codexApp+"/chat/") {
			t.Fatalf("the question %+v asks for %q", record, record.AskerProgram)
		}
		t.Logf("question text: %q", record.Text)
		notice := func(words string) {
			t.Helper()
			for deadline := testWaitDeadline(t); ; {
				watch := opencode.call(t, ctx, "oa_messages_watch", map[string]any{"wait_ms": 0})
				wake, _ := watch["wake"].(string)
				if wake != "" {
					reserved := opencode.call(t, ctx, "oa_messages_watch", map[string]any{"wait_ms": 0, "reserve_wake": wake, "adapter_key": adapterKey})
					if ticket, _ := reserved["wake_ticket"].(string); ticket != "" {
						read := opencode.call(t, ctx, "oa_messages_read", map[string]any{"wake_ticket": ticket})
						encoded, _ := json.Marshal(read)
						if strings.Contains(string(encoded), words) {
							return
						}
					}
				}
				if time.Now().After(deadline) {
					t.Fatalf("no notice %q in %v", words, opencode.diagnostics.String())
				}
				time.Sleep(50 * time.Millisecond)
			}
		}
		if _, outcome, err := book.AnswerApplicationIfPendingAuthorized(id, "allow", nil); err != nil || outcome != "answered" {
			t.Fatal("answer Allow", outcome, err)
		}
		notice("tools are allowed")
	})
	t.Run("reply-only rename", func(t *testing.T) {
		renameTo(t, "Agent 2")
		for deadline := testWaitDeadline(t); ; {
			if got := listedTitle(); got == "Agent 2" {
				return
			} else if time.Now().After(deadline) {
				t.Fatalf("listed title %q, want %q", got, "Agent 2")
			}
			time.Sleep(50 * time.Millisecond)
		}
	})
}

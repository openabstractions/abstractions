//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	facaderuntime "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// One journey in one process set: an OpenCode chat (OpenCode's helper
// gateway process, called with the plugin's own oa_chat_held_action
// requests) stops a tool call; the runtime picks the Claude chat that last
// sent to it and
// raises the pair question, which the test's own person allows; the Claude
// gateway process's watch is woken, its chat lists and answers once
// through the real gateway backend; the asking app goes on; Activity shows
// the answer. Every question is answered inside the test.
func TestActionApprovalJourneyFromAskToAnswer(t *testing.T) {
	const (
		opencodeApp = "oa-opencode-integration"
		adapterKey  = "0123456789abcdef0123456789abcdef"
	)
	folder := t.TempDir()
	run, _ := messages1608Fixture(t)
	// OpenCode's plugin is a plug whose chats are its calls' sessions; no
	// box launches them.
	savedBoxOf := catalogueBoxOf
	catalogueBoxOf = func(helper string) (string, bool) {
		if helper == opencodeApp {
			return "", false
		}
		return savedBoxOf(helper)
	}
	t.Cleanup(func() { catalogueBoxOf = savedBoxOf })
	register := func(name, title string) wire.ApplicationDescriptor {
		t.Helper()
		helper := filepath.Join(folder, name+".exe")
		writeMessagesGatewayFixture(t, helper)
		descriptor := wire.ApplicationDescriptor{Name: name, Title: title, Program: identity.NormalizeSubjectProgram(helper)}
		if got := run.d.register(run.ctx, run.f.panel, descriptor); got.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatal(name, got)
		}
		agent1478Set(t, run, name, "", true)
		answer(t, run.f, agent1478Question(t, run, name).ID, "keep")
		agent1478Wait(t, run, name, "enrolled")
		return descriptor
	}
	run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := run.d.attachApplicationV3(run.ctx, updateCarryDecoder); err != nil {
		t.Fatal(err)
	}
	claude := register(routingClaude, "Claude")
	register(opencodeApp, "OpenCode")
	// Claude's helper registers again from its installed manifest, whose
	// Panel manifest states each turn's start; its enrollment carries.
	v, f := updateCarryFile(t, privateInput(t, "..", "adopters", "claude", "manifest"), claude.Program)
	if out := takeOver090(t, run, claude.Name, claude.Program, v, f); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("Claude's installed registration: %+v", out)
	}
	waitDirectory(t, run.d, func() bool { return approvalAnswerer(run.ctx, run.d, claude.Name) })

	a, policy := run.f.a, run.f.a.rights
	policy.applications = run.d
	if _, err := policy.policy.PrepareMetaHolderContext(run.ctx); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{ActionApplicationMessage, grants.ApplicationMessageFullToolsAction} {
		if err := policy.policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	claudeSubject := rights.Subject{Account: policy.owner, Program: claude.Program}
	// The person lets Claude message OpenCode, so the two chats share a
	// thread.
	if err := policy.policy.Set(claudeSubject, ActionApplicationMessage, "app:"+opencodeApp, true); err != nil {
		t.Fatal(err)
	}
	if err := run.d.refreshMessageParties(run.ctx); err != nil {
		t.Fatal(err)
	}
	var activityMu sync.Mutex
	var activity []string
	run.d.activity = func(event, line string, _ map[string]string) {
		activityMu.Lock()
		defer activityMu.Unlock()
		activity = append(activity, event+" "+line)
	}

	appEndpoint := fullEndpoint(t, "journey-applications")
	apps, err := listenApplications(appEndpoint, run.d, policy.owner, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	apps.messages, err = openMessageStore(run.state, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	apps.messageRights = policy
	wireActionApprovals(policy, apps, run.d)
	a.endpoint = fullEndpoint(t, "journey-questions")
	opts := facaderuntime.Options{Endpoint: fullEndpoint(t, "journey-runtime"), LogEndpoint: fullEndpoint(t, "journey-log"), ConfigEndpoint: fullEndpoint(t, "journey-config"), ConfigWithoutMachine: true, Sink: remoteTestSink(func(logstore.Record) error { return nil }), Applications: apps, ApplicationsEndpoint: appEndpoint}
	a.configure(&opts)
	opts.RightsPolicy, opts.RightsEndpoint = policy.policy, fullEndpoint(t, "journey-rights")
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
		if err := <-done; err != nil {
			t.Error(err)
		}
	})

	startGateway := func(g *directionGateway, chatServer bool, env ...string) {
		t.Helper()
		config, err := json.Marshal(struct {
			Endpoint, State, Application, Context string
			Server                                listen.ServerExpectation
			ChatServer                            bool
			PlugWithoutOpenTurns                  bool
		}{opts.Endpoint, t.TempDir(), g.application, "journey-" + g.name, runtimeExpectation(t), chatServer, chatServer})
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, filepath.Join(folder, g.application+".exe"), "-test.run=^TestAgentStartGatewayFixture$", "-test.count=1")
		cmd.Env = append(append(os.Environ(), "OA_RECEIVER_START_GATEWAY_FIXTURE="+string(config)), env...)
		g.diagnostics = new(bytes.Buffer)
		cmd.Stderr = g.diagnostics
		if g.session, err = mcp.NewClient(&mcp.Implementation{Name: "journey-" + g.name, Version: "fixture"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil); err != nil {
			t.Fatal(g.name, "gateway", err, g.diagnostics.String())
		}
		t.Cleanup(func() { g.session.Close() })
		t.Cleanup(func() {
			if t.Failed() {
				t.Logf("%s gateway diagnostics: %s", g.name, g.diagnostics.String())
			}
		})
	}
	// OpenCode's chat opens through the plugin's session start.
	asking := &directionGateway{name: "opencode", application: opencodeApp, chat: "ses_journey_opencode", title: "Fix build"}
	asking.meta = mcp.Meta{"threadId": asking.chat, "chatTitle": asking.title}
	startGateway(asking, true)
	asking.start(t, ctx, "oa_chat_start", map[string]any{"adapter_key": adapterKey})
	eventuallyInTest(t, "OpenCode's chat inbox opening", func() bool {
		run.d.mu.Lock()
		defer run.d.mu.Unlock()
		if run.d.nativeInboxes != nil {
			for _, row := range run.d.nativeInboxes.rows {
				if row.application == opencodeApp && row.chatID == asking.chat && !row.sourceOnly && run.d.receivingNativeInboxLocked(*row) {
					asking.context = row.context
				}
			}
		}
		return asking.context != ""
	})

	// Claude's gateway process serves its plug's chat, the session Claude
	// Code names; its Mod starts the chat.
	claudeChat := &directionGateway{name: "claude", application: claude.Name, chat: "33333333-3333-4333-8333-000000000001"}
	startGateway(claudeChat, true, "CLAUDE_CODE_SESSION_ID="+claudeChat.chat, "CLAUDE_CONFIG_DIR="+t.TempDir())
	const claudeKey = "fedcba9876543210fedcba9876543210"
	claudeChat.start(t, ctx, "oa_chat_start", map[string]any{"chat_title": "Review", "adapter_key": claudeKey})
	diagnostics := claudeChat.diagnostics
	// step is the end of one step's wait: a twentieth of the test's time
	// left, so a red step names what it waited for within seconds.
	step := func() time.Time {
		end, ok := t.Deadline()
		if !ok {
			end = testWaitDeadline(t)
		}
		return time.Now().Add(time.Until(end) / 20)
	}
	waitStep := func(what string, check func() bool) {
		t.Helper()
		for until := step(); !check(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(until) {
				t.Fatalf("%s did not happen within its step", what)
			}
		}
	}
	// toolResult is a tool's JSON result, from its structured content or
	// from the text after the notice line.
	toolResult := func(out *mcp.CallToolResult) map[string]any {
		var result map[string]any
		encoded, _ := json.Marshal(out.StructuredContent)
		_ = json.Unmarshal(encoded, &result)
		for _, c := range out.Content {
			if text, ok := c.(*mcp.TextContent); ok && result == nil {
				if _, raw, cut := strings.Cut(text.Text, "\n"); !cut || json.Unmarshal([]byte(raw), &result) != nil {
					_ = json.Unmarshal([]byte(text.Text), &result)
				}
			}
		}
		return result
	}
	// callOn answers the tool's result once the gateway admits tools, as
	// it does once its chat's inbox has opened.
	callOn := func(g *directionGateway, tool string, args any) map[string]any {
		t.Helper()
		var result map[string]any
		last := ""
		defer func() {
			if t.Failed() {
				t.Log(g.name, tool, "last answer:", last)
			}
		}()
		waitStep(g.name+" answering "+tool, func() bool {
			call, cancel := context.WithDeadline(ctx, step())
			defer cancel()
			out, err := g.session.CallTool(call, &mcp.CallToolParams{Name: tool, Arguments: args, Meta: g.meta})
			if err != nil || out.IsError {
				if last = fmt.Sprint(err); out != nil {
					last = directionToolText(out)
				}
				return false
			}
			result = toolResult(out)
			return true
		})
		return result
	}
	call := func(tool string, args any) map[string]any { return callOn(claudeChat, tool, args) }
	// held makes one plugin call. OpenCode's chat is open by now, so any
	// refusal is definite.
	held := func(args map[string]any) map[string]any {
		t.Helper()
		args["adapter_key"] = adapterKey
		out, err := asking.session.CallTool(ctx, &mcp.CallToolParams{Name: "oa_chat_held_action", Arguments: args, Meta: asking.meta})
		if err != nil {
			t.Fatal("oa_chat_held_action", args["op"], err, asking.diagnostics.String())
		}
		if out.IsError {
			t.Fatal("oa_chat_held_action", args["op"], directionToolText(out), asking.diagnostics.String())
		}
		return toolResult(out)
	}
	// The stopped call reads a file in a Temp folder outside OpenCode's
	// project: an answering agent may approve it. OpenCode asks with the
	// pattern path.join(folder, "*"), and the plugin sends the folder.
	outside := t.TempDir()
	target := filepath.Join(outside, "notes.txt")
	if err := os.WriteFile(target, []byte("notes"), 0o600); err != nil {
		t.Fatal(err)
	}
	stopped, _ := json.Marshal(map[string]string{"filePath": target})

	// Claude's chat writes to the asking chat: it is the chat the approval
	// goes to.
	if sent := call(gateway.ToolMessagesSend, map[string]any{"receiver": "app:" + opencodeApp, "context": asking.context, "kind": "note", "body": "Please read the notes."}); sent["outcome"] != "sent" {
		t.Fatal("Claude's message did not reach the asking chat", sent)
	}
	watched := call(gateway.ToolMessagesWatch, gateway.MessagesWatchInput{AdapterKey: claudeKey})

	// OpenCode stops its tool call; the person is asked once whether
	// Claude may answer it, and allows it.
	if asked := held(map[string]any{"op": "ask", "id": "per_journey", "kind": "outside_folder", "tool": "external_directory", "targets": []string{outside}, "call": string(stopped)}); asked["outcome"] != "ok" || asked["verdict"] != "wait" {
		t.Fatal("OpenCode's stopped call was not raised", asked)
	}
	pair := ""
	waitStep("the person being asked whether Claude may answer OpenCode", func() bool {
		entries, _, err := a.book.ApplicationHistoryScoped()
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if !e.Record.Pending() {
				continue
			}
			if p, action, resource, ok := asks.FirstUse(e.Record.Key, e.Record.About, e.Record.Text); ok &&
				oasetup.SamePrograms(p, claude.Program) && action == asks.AnswerAction && resource == "app:"+opencodeApp {
				pair = e.Record.ID
				continue
			}
			unexpectedQuestion(t, e.Record)
		}
		return pair != ""
	})
	// The person allows it in the popup: the Book records the answer and
	// the operator path writes the pair rule.
	before := run.f.revision(t)
	answer(t, run.f, pair, "allow")
	if edit, err := a.applyOperatorAllow(ctx, run.f.panel, before, pair, func() error { return nil }); err != nil || edit.Outcome != rights.PolicyEditOutcomeApplied {
		t.Fatal("the person's Allow was not saved", edit, err)
	}

	if got := policy.policy.Decide(claudeSubject, asks.AnswerAction, "app:"+opencodeApp).Outcome; got != rights.DecisionOutcomePermitted {
		t.Fatal("the person's Allow did not write the pair rule for Claude's helper:", got)
	}
	// Claude's watch wakes for the approval.
	approval := ""
	until := step()
	for revision, _ := watched["revision"].(string); approval == ""; {
		out := call(gateway.ToolMessagesWatch, gateway.MessagesWatchInput{AdapterKey: claudeKey, Revision: revision, WaitMs: time.Until(until).Milliseconds() / 4})
		approval, _ = out["approval_wake"].(string)
		revision, _ = out["revision"].(string)
		if approval == "" && time.Now().After(until) {
			t.Fatal("Claude's chat was never told of the approval", out)
		}
	}
	// Claude's Mod starts the approval's turn, OpenAbstractions' own.
	call(gateway.ToolMessagesWatch, gateway.MessagesWatchInput{AdapterKey: claudeKey, ReserveApproval: approval})
	listed := call("oa_asks_list_action_approvals", gateway.AsksPageInput{Limit: 16})
	if encoded, _ := json.Marshal(listed); !strings.Contains(string(encoded), approval) || !strings.Contains(string(encoded), `notes.txt`) || !strings.Contains(string(encoded), filepath.Base(outside)) {
		t.Fatal("the approval was not listed", string(encoded))
	}
	call("oa_asks_answer_action_approval", gateway.AsksAnswerInput{ID: approval, Option: "once"})

	// OpenCode's plugin watches its held call, replies once and settles.
	verdict := ""
	for until := step(); verdict != "once"; {
		watched := held(map[string]any{"op": "watch", "id": "per_journey", "wait_ms": time.Until(until).Milliseconds() / 4})
		verdict, _ = watched["verdict"].(string)
		if verdict != "wait" && verdict != "once" || verdict == "wait" && time.Now().After(until) {
			t.Fatal("OpenCode read", watched, diagnostics.String())
		}
	}
	if settled := held(map[string]any{"op": "settle", "id": "per_journey"}); settled["outcome"] != "ok" {
		t.Fatal("OpenCode's settle", settled)
	}
	entries, _, err := a.book.ApplicationHistoryScoped()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Record.Pending() {
			unexpectedQuestion(t, e.Record)
		}
	}
	activityMu.Lock()
	defer activityMu.Unlock()
	if len(activity) == 0 || !strings.HasPrefix(activity[len(activity)-1], "asks.action.answered ") {
		t.Fatal("Activity does not show the answer", activity)
	}
}

// unexpectedQuestion fails the test with a question it did not expect, as
// the window would have shown it.
func unexpectedQuestion(t *testing.T, r asks.Record) {
	t.Helper()
	t.Fatalf("the runtime asked a question the test did not expect: %s (%s): %s", r.Key, r.About, r.Text)
}

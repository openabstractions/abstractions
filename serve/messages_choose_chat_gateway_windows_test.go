//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	facaderuntime "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"

	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// chooseChatInstructions is the server instructions' sentence on several
// live chats (architect ruling 2026-11-28, decisions/RULING-2026-11-28-receiver-choice.md).
const chooseChatInstructions = "One live chat receives directly. If several can, nothing is sent and the result lists them with hints: send again with receiver, body and one choice's context."

// chooseChatRig is a real runtime, registry and Messages store with live
// Claude chats, and the actual gateway process of a sender the person has
// allowed to message Claude.
type chooseChatRig struct {
	t            *testing.T
	ctx          context.Context
	apps         *applicationsHost
	claude       *messagesReceiver
	session      *mcp.ClientSession
	diagnostics  *bytes.Buffer
	instructions string
	chats        []chooseChatLive
}

type chooseChatLive struct{ instance, context string }

// newChooseChatRig opens one live Claude chat per title, in order, and
// connects the sender's gateway.
func newChooseChatRig(t *testing.T, senderApplication string, titles ...string) *chooseChatRig {
	run, _ := messages1608Fixture(t)
	folder := t.TempDir()
	helper := filepath.Join(folder, senderApplication+".exe")
	writeMessagesGatewayFixture(t, helper)
	sender := wire.ApplicationDescriptor{Name: senderApplication, Title: "Choose-chat sender", Program: identity.NormalizeSubjectProgram(helper)}
	if got := run.d.register(run.ctx, run.f.panel, sender); got.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(got)
	}
	agent1478Set(t, run, sender.Name, "", true)
	answer(t, run.f, agent1478Question(t, run, sender.Name).ID, "keep")
	agent1478Wait(t, run, sender.Name, "enrolled")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	claudeImage := filepath.Join(folder, "claude-choose-peer.exe")
	if err := os.WriteFile(claudeImage, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	agent1478Register(t, run, routingClaude, identity.NormalizeSubjectProgram(claudeImage))
	agent1478Set(t, run, routingClaude, "", true)
	answer(t, run.f, agent1478Question(t, run, routingClaude).ID, "keep")
	agent1478Wait(t, run, routingClaude, "enrolled")
	run.d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
	if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	policy := run.f.a.rights
	if err := policy.policy.RegisterAction(ActionApplicationMessage); err != nil {
		t.Fatal(err)
	}
	// The person allows the sender to message Claude; disclosure of the
	// choices depends on it.
	if err := policy.policy.Set(rights.Subject{Account: policy.owner, Program: sender.Program}, ActionApplicationMessage, "app:"+routingClaude, true); err != nil {
		t.Fatal(err)
	}
	appEndpoint := fullEndpoint(t, "choose-chat-applications")
	apps, err := listenApplications(appEndpoint, run.d, policy.owner, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	apps.messages, err = openMessageStore(run.state, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	apps.messageRights = policy
	opts := facaderuntime.Options{Endpoint: fullEndpoint(t, "choose-chat-runtime"), LogEndpoint: fullEndpoint(t, "choose-chat-log"), ConfigEndpoint: fullEndpoint(t, "choose-chat-config"), ConfigWithoutMachine: true, Sink: remoteTestSink(func(logstore.Record) error { return nil }), Applications: apps, ApplicationsEndpoint: appEndpoint}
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

	claudeCall, _ := messages1608CallImage(t, claudeImage)
	rig := &chooseChatRig{t: t, ctx: ctx, apps: apps, claude: &messagesReceiver{host: apps, call: claudeCall, ctx: ctx}, diagnostics: new(bytes.Buffer)}
	f := &messagesObserveRun{run: run}
	for i, title := range titles {
		if i > 0 {
			time.Sleep(10 * time.Millisecond)
		}
		instance, context := messagesTypedChatAt(t, f, rig.claude, routingClaude, fmt.Sprintf("chat-%d", i), title, fmt.Sprintf("source-%d", i))
		rig.chats = append(rig.chats, chooseChatLive{instance: instance, context: context})
	}

	config, err := json.Marshal(struct {
		Endpoint, State, Application, Context string
		Server                                listen.ServerExpectation
	}{opts.Endpoint, t.TempDir(), sender.Name, "choose-chat-sender", runtimeExpectation(t)})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, helper, "-test.run=^TestAgentStartGatewayFixture$", "-test.count=1")
	cmd.Env = append(os.Environ(), "OA_RECEIVER_START_GATEWAY_FIXTURE="+string(config))
	cmd.Stderr = rig.diagnostics
	rig.session, err = mcp.NewClient(&mcp.Implementation{Name: "choose-chat-host", Version: "fixture"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal("gateway connection", err, rig.diagnostics.String())
	}
	t.Cleanup(func() { rig.session.Close() })
	rig.instructions = rig.session.InitializeResult().Instructions
	return rig
}

// call runs one tool through the gateway and returns its structured result
// and its text for the model.
func (r *chooseChatRig) call(tool string, args map[string]any) (map[string]any, string) {
	t := r.t
	t.Helper()
	var out *mcp.CallToolResult
	var err error
	// The gateway admits tools once its inbox has opened.
	for deadline := testWaitDeadline(t); ; {
		out, err = r.session.CallTool(r.ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err == nil && !out.IsError || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil || out.IsError {
		t.Fatal(tool, out, err, r.diagnostics.String())
	}
	encoded, err := json.Marshal(out.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal(encoded, &result); err != nil {
		t.Fatal(string(encoded), err)
	}
	var text []string
	for _, content := range out.Content {
		if value, ok := content.(*mcp.TextContent); ok {
			text = append(text, value.Text)
		}
	}
	return result, strings.Join(text, "\n")
}

func (r *chooseChatRig) send(args map[string]any) (map[string]any, string) {
	r.t.Helper()
	return r.call("oa_messages_send", args)
}

// inbox reads a live chat's messages.
func (r *chooseChatRig) inbox(chat chooseChatLive) []msg.Message {
	r.t.Helper()
	page, err := r.claude.Wait(chat.instance, chat.context, msg.ViewBody, "", "", 0)
	if err != nil || page.Outcome != msg.OutcomePage {
		r.t.Fatal("chat inbox", page, err)
	}
	return page.Messages
}

// storedKey is the idempotency key a delivered message was accepted under.
func (r *chooseChatRig) storedKey(delivered msg.Message) string {
	r.t.Helper()
	record, _, err := r.apps.messages.readByID(r.ctx, delivered.Header.MessageID)
	if err != nil || record == nil {
		r.t.Fatal(record, err)
	}
	stored, err := decodeRetainedMessageRequest(record.Spec)
	if err != nil {
		r.t.Fatal(err)
	}
	return stored.IdempotencyKey
}

// Architect ruling P3, 2026-11-22, end to end: the actual gateway process
// sends by program name through the runtime to two live Claude chats. It
// receives ambiguous_receiver with the ruling's result text and hints and
// nothing is delivered; the resend with the chosen row's context and the
// same idempotency key is delivered there under that key.
func TestMessagesChooseChatThroughGatewayAndRuntime(t *testing.T) {
	rig := newChooseChatRig(t, "oa-codex-integration", "Pictures", "Reports")
	pictures, reports := rig.chats[0], rig.chats[1]
	if !strings.Contains(rig.instructions, chooseChatInstructions) || strings.Contains(rig.instructions, "newest opened live inbox") {
		t.Fatal("gateway instructions", rig.instructions)
	}

	// The sender messaged Pictures before: it carries last_exchanged.
	first, _ := rig.send(map[string]any{"receiver": "Claude", "context": pictures.context, "kind": "note", "body": "Earlier note."})
	if first["outcome"] != "sent" || first["context"] != pictures.context {
		t.Fatal("earlier note", first)
	}

	const key = "choose-chat-key"
	body := "Please check the draft."
	ambiguous, _ := rig.send(map[string]any{"receiver": "Claude", "kind": "note", "body": body, "idempotency_key": key})
	if ambiguous["outcome"] != "ambiguous_receiver" || ambiguous["send_arguments"] != nil {
		t.Fatal("program-only send to two live chats", ambiguous)
	}
	guidance, _ := ambiguous["guidance"].(string)
	if !strings.HasPrefix(guidance, "Several Claude chats can receive: ") || !strings.Contains(guidance, `"Pictures" (last_exchanged)`) || !strings.Contains(guidance, "Nothing was sent.") {
		t.Fatal("ambiguous_receiver result text", guidance)
	}
	choices, _ := ambiguous["choices"].([]any)
	if len(choices) != 2 {
		t.Fatal("choices", ambiguous)
	}
	rows := make([]map[string]any, len(choices))
	for i, choice := range choices {
		rows[i], _ = choice.(map[string]any)
		if rows[i]["Program"] != "app:"+routingClaude {
			t.Fatal("choice program", rows[i])
		}
	}
	if rows[0]["Context"] != reports.context || rows[0]["ChatTitle"] != "Reports" || rows[0]["Hints"] != nil || rows[1]["Context"] != pictures.context || rows[1]["ChatTitle"] != "Pictures" {
		t.Fatal("choices are not the live chats, most recently opened first", rows)
	}
	if hints, _ := rows[1]["Hints"].([]any); !slices.Equal(hints, []any{"last_exchanged"}) {
		t.Fatal("last_exchanged hint", rows)
	}
	if got := rig.inbox(reports); len(got) != 0 {
		t.Fatal("an ambiguous send delivered", got)
	}
	if got := rig.inbox(pictures); len(got) != 1 {
		t.Fatal("an ambiguous send delivered", got)
	}

	// The agent resends with the chosen row's context and the same key.
	resent, text := rig.send(map[string]any{"receiver": "Claude", "context": rows[0]["Context"], "kind": "note", "body": body, "idempotency_key": key})
	if resent["outcome"] != "sent" || resent["context"] != reports.context || resent["chat_title"] != "Reports" || !strings.Contains(text, `Tell the person the chat title the result names: "Reports".`) {
		t.Fatal("resend with the chosen context", resent, text)
	}
	delivered := rig.inbox(reports)
	if len(delivered) != 1 || delivered[0].Body != body {
		t.Fatal("chosen chat inbox", delivered)
	}
	if got := rig.storedKey(delivered[0]); got != key {
		t.Fatal("the resend did not reuse the idempotency key", got)
	}
}

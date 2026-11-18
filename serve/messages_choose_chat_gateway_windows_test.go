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

// chooseChatInstructions is the server instructions' sentence on naming a
// chat.
const chooseChatInstructions = "If the result lists chats, pick the one the person means from your conversation and send again with its context; if you can't tell, ask the person, naming the listed chats."

// chooseChatRig is a real runtime, registry and Messages store with live
// Claude chats, and the actual gateway process of a sender the person has
// allowed to message Claude.
type chooseChatRig struct {
	t            *testing.T
	ctx          context.Context
	run          *selfRegisteredRun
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
	return newChooseChatRigWith(t, senderApplication, nil, titles...)
}

// newChooseChatRigWith is newChooseChatRig with more agents: agents runs
// once Claude is enrolled, before the registry's roles are read, with the
// sender the person allows to message.
func newChooseChatRigWith(t *testing.T, senderApplication string, agents func(run *selfRegisteredRun, folder string, sender rights.Subject), titles ...string) *chooseChatRig {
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
	exe := testProgram(t)
	raw, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	claudeImage := filepath.Join(folder, "claude-choose-peer.exe")
	if err := os.WriteFile(claudeImage, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	// Claude's registration title is the word the person and the model
	// name it by; the gateway learns it from the runtime's listing.
	if got := run.d.register(run.ctx, run.f.panel, wire.ApplicationDescriptor{Name: routingClaude, Title: "Claude", Program: identity.NormalizeSubjectProgram(claudeImage)}); got.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(got)
	}
	agent1478Set(t, run, routingClaude, "", true)
	answer(t, run.f, agent1478Question(t, run, routingClaude).ID, "keep")
	agent1478Wait(t, run, routingClaude, "enrolled")
	if agents != nil {
		agents(run, folder, rights.Subject{Account: run.f.a.rights.owner, Program: sender.Program})
	}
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
	rig := &chooseChatRig{t: t, ctx: ctx, run: run, apps: apps, claude: &messagesReceiver{host: apps, call: claudeCall, ctx: ctx}, diagnostics: new(bytes.Buffer)}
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

// close ends a live chat's presence, as its program does when the chat
// closes; the chat stays known and reads its messages when it opens.
func (r *chooseChatRig) close(chat chooseChatLive) {
	r.t.Helper()
	pin, err := r.claude.call.RetainProcess()
	if err != nil {
		r.t.Fatal(err)
	}
	_, subject, session, _, err := nativeInboxPeer(pin, time.Now())
	pin.Close()
	if err != nil {
		r.t.Fatal(err)
	}
	if out := r.run.d.withdrawInSession(r.run.ctx, subject, session, routingClaude, chat.instance); out.Outcome != wire.ApplicationOutcomeApplied {
		r.t.Fatal("close chat", out)
	}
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

// End to end: the actual gateway process sends by program name through the
// runtime with two live Claude chats. The name alone sends nothing and lists
// the chats; a send with the chosen chat's context reaches that chat under
// the caller's idempotency key.
func TestMessagesChooseChatThroughGatewayAndRuntime(t *testing.T) {
	rig := newChooseChatRig(t, "oa-codex-integration", "Pictures", "Reports")
	pictures, reports := rig.chats[0], rig.chats[1]
	if !strings.Contains(rig.instructions, chooseChatInstructions) || strings.Contains(rig.instructions, "latest chat") {
		t.Fatal("gateway instructions", rig.instructions)
	}
	const key = "choose-chat-key"
	body := "Please check the draft."
	refused, text := rig.send(map[string]any{"receiver": "Claude", "kind": "note", "body": body, "idempotency_key": key})
	choices, _ := refused["choices"].([]any)
	if refused["outcome"] != "chat_required" || len(choices) != 2 || !strings.Contains(text, "Nothing was sent. Name the Claude chat:") {
		t.Fatal("a program-only send did not ask for the chat", refused, text)
	}
	if len(rig.inbox(pictures)) != 0 || len(rig.inbox(reports)) != 0 {
		t.Fatal("a program-only send delivered a message")
	}
	sent, text := rig.send(map[string]any{"receiver": "Claude", "context": reports.context, "kind": "note", "body": body, "idempotency_key": key})
	if sent["outcome"] != "sent" || sent["context"] != reports.context || sent["chat_title"] != "Reports" || !strings.Contains(text, `Tell the person the chat title the result names: "Reports".`) {
		t.Fatal("a send naming its chat did not reach it", sent, text)
	}
	delivered := rig.inbox(reports)
	if len(delivered) != 1 || delivered[0].Body != body {
		t.Fatal("named chat inbox", delivered)
	}
	if got := rig.storedKey(delivered[0]); got != key {
		t.Fatal("the send did not use the idempotency key", got)
	}
	if got := rig.inbox(pictures); len(got) != 0 {
		t.Fatal("the other chat received the message", got)
	}
}

// An open chat comes before a closed chat exchanged last, and each choice says
// whether its chat is open now.
func TestMessagesChooseChatSaysWhichChatsAreOpen(t *testing.T) {
	rig := newChooseChatRig(t, "oa-codex-integration", "Pictures", "Reports")
	pictures := rig.chats[0]
	if sent, text := rig.send(map[string]any{"receiver": "Claude", "context": pictures.context, "kind": "note", "body": "First draft.", "idempotency_key": "choose-open-1"}); sent["outcome"] != "sent" {
		t.Fatal("exchange with Pictures", sent, text)
	}
	rig.close(pictures)
	refused, text := rig.send(map[string]any{"receiver": "Claude", "kind": "note", "body": "Second draft.", "idempotency_key": "choose-open-2"})
	choices, _ := refused["choices"].([]any)
	if refused["outcome"] != "chat_required" || len(choices) != 2 {
		t.Fatal("a program-only send did not ask for the chat", refused, text)
	}
	first, _ := choices[0].(map[string]any)
	second, _ := choices[1].(map[string]any)
	if first["Context"] == pictures.context || second["Context"] != pictures.context {
		t.Fatal("the open chat is not listed before the closed chat exchanged last", choices, text)
	}
	guidance, _ := refused["guidance"].(string)
	picturesAt, reportsAt := strings.Index(guidance, `"Pictures" (closed; it reads the message when it opens`), strings.Index(guidance, `"Reports" (open now`)
	if reportsAt < 0 || picturesAt < reportsAt || strings.Count(guidance, "open now") != 1 {
		t.Fatal("chat_required text does not state each chat's state", text)
	}
}

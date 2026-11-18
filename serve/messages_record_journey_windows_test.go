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
	"sync"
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

// The messaging record journey. A Claude chat and a Codex
// chat run as actual gateway processes against the real runtime, registry
// and Messages store. The journey is a plain exchange, a Claude compaction, a
// Claude resume in a new process, and a Codex helper killed by PID and
// restarted, with both directions after each step. Every send names only
// the program, so reach comes from the store. Every wait is a long poll or an
// event from the helper.
//
// Invariants, checked at every step:
//   - a send to a known chat never answers no_reachable_chat;
//   - each message is in exactly one page;
//   - the unread count equals the next page's length;
//   - each new message wakes its chat once: Claude's watch offers its wake
//     once, as its Mod reserves it, and Codex's receiver queues one pointer.
func TestMessagesRecordJourney(t *testing.T) {
	folder := t.TempDir()
	raw := messagesGatewayImage(t)
	run, _ := messages1608Fixture(t)
	const (
		claudeApp = routingClaude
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
	if err := policy.policy.RegisterAction(ActionApplicationMessage); err != nil {
		t.Fatal(err)
	}
	for _, direction := range [][2]string{{claudeApp, codexApp}, {codexApp, claudeApp}} {
		if err := policy.policy.Set(rights.Subject{Account: policy.owner, Program: programs[direction[0]]}, ActionApplicationMessage, "app:"+direction[1], true); err != nil {
			t.Fatal(err)
		}
	}
	appEndpoint := fullEndpoint(t, "record-journey-applications")
	apps, err := listenApplications(appEndpoint, run.d, policy.owner, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	if apps.messages, err = openMessageStore(run.state, time.Now); err != nil {
		t.Fatal(err)
	}
	apps.messageRights = policy
	opts := facaderuntime.Options{Endpoint: fullEndpoint(t, "record-journey-runtime"), LogEndpoint: fullEndpoint(t, "record-journey-log"), ConfigEndpoint: fullEndpoint(t, "record-journey-config"), ConfigWithoutMachine: true, Sink: remoteTestSink(func(logstore.Record) error { return nil }), Applications: apps, ApplicationsEndpoint: appEndpoint}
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

	j := &recordJourney{t: t, ctx: ctx, endpoint: opts.Endpoint, server: runtimeExpectation(t), project: t.TempDir(), claudeConfig: t.TempDir(), seen: map[string]string{}}
	claude := &recordChat{name: "Claude", application: claudeApp, helper: helpers[claudeApp], chat: "33333333-3333-4333-8333-00000000000c", title: "Journey chat", adapterKey: strings.Repeat("5a", 16), stderr: newRecordStderr()}
	codex := &recordChat{name: "Codex", application: codexApp, helper: helpers[codexApp], chat: "44444444-4444-4444-8444-000000000001", stderr: newRecordStderr()}
	claude.state, codex.state = t.TempDir(), t.TempDir()
	j.start(claude)
	j.start(codex)

	exchange := func(step string) {
		t.Helper()
		j.claudeToCodex(claude, codex, step)
		j.codexToClaude(codex, claude, step)
	}

	// A plain exchange.
	exchange("plain")

	// Compaction: Claude's host starts the same session again in the same
	// process and nothing else; no tool reopens the inbox.
	j.bind(claude)
	if offered := j.watch(claude, nil); offered.Wake != "" || offered.unread() != 0 {
		t.Fatal("compaction re-offered a woken message", offered)
	}
	exchange("compaction")

	// Resume: Claude exits. Codex reaches the chat from the store while no
	// Claude process runs. The resumed process binds the same session and
	// its model's first OA call is the wait that reads the message.
	j.stop(claude, false)
	pending := j.send(codex, claude, "resume")
	j.start(claude)
	j.wokenOnce(claude)
	j.read(claude, pending)
	exchange("resume")

	// Codex's helper is killed by PID. Claude reaches the Codex chat from the
	// store; the restarted helper queues one wake for that message and none
	// for the messages woken before the kill.
	j.stop(codex, true)
	pending = j.send(claude, codex, "kill")
	j.start(codex)
	j.queuedOnce(codex)
	j.read(codex, pending)
	exchange("restart")

	// A final message flushes any late duplicate wake.
	j.claudeToCodex(claude, codex, "final")
	if extra := len(codex.stderr.queued); extra != 0 {
		t.Fatal("Codex was woken more than once per message", extra)
	}
}

// recordJourney holds the runtime the chats connect to and the journey's
// message ledger.
type recordJourney struct {
	t                     *testing.T
	ctx                   context.Context
	endpoint              string
	server                listen.ServerExpectation
	project, claudeConfig string
	notes                 int
	// seen maps each read message ID to the step whose page held it.
	seen map[string]string
}

// recordChat is one agent chat: the actual gateway process of its program,
// replaced when the chat resumes or its helper restarts.
type recordChat struct {
	name, application, helper, chat, title, adapterKey, state string
	context                                                   string
	stderr                                                    *recordStderr
	cmd                                                       *exec.Cmd
	session                                                   *mcp.ClientSession
	meta                                                      mcp.Meta
}

// recordStderr keeps a helper's diagnostics and signals each pointer the
// fixture's Codex queue runner reports.
type recordStderr struct {
	mu      sync.Mutex
	text    bytes.Buffer
	partial []byte
	queued  chan struct{}
	// lines signals that the helper wrote a line: its receiver reports each
	// state change there.
	lines chan struct{}
}

func newRecordStderr() *recordStderr {
	return &recordStderr{queued: make(chan struct{}, 256), lines: make(chan struct{}, 1)}
}

func (w *recordStderr) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.text.Write(p)
	w.partial = append(w.partial, p...)
	for {
		i := bytes.IndexByte(w.partial, '\n')
		if i < 0 {
			break
		}
		if strings.TrimSpace(string(w.partial[:i])) == "OA_FIXTURE_CODEX_QUEUED" {
			w.queued <- struct{}{}
		}
		select {
		case w.lines <- struct{}{}:
		default:
		}
		w.partial = w.partial[i+1:]
	}
	return len(p), nil
}

func (w *recordStderr) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.text.String()
}

// start launches the chat's gateway process and binds its chat as the
// shipped host does.
func (j *recordJourney) start(c *recordChat) {
	t := j.t
	t.Helper()
	config, err := json.Marshal(struct {
		Endpoint, State, Application, Context string
		Server                                listen.ServerExpectation
		ChatServer                            bool
	}{j.endpoint, c.state, c.application, "record-journey-" + strings.ToLower(c.name), j.server, true})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(j.ctx, c.helper, "-test.run=^TestAgentStartGatewayFixture$", "-test.count=1")
	cmd.Env = append(os.Environ(), "OA_RECEIVER_START_GATEWAY_FIXTURE="+string(config))
	switch c.application {
	case routingClaude:
		cmd.Dir = j.project
		cmd.Env = append(cmd.Env, "CLAUDE_CODE_SESSION_ID="+c.chat, "CLAUDE_CONFIG_DIR="+j.claudeConfig)
	default:
		c.meta = mcp.Meta{"threadId": c.chat}
	}
	cmd.Stderr = c.stderr
	session, err := mcp.NewClient(&mcp.Implementation{Name: "record-journey-" + strings.ToLower(c.name), Version: "fixture"}, nil).Connect(j.ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal("gateway connection", c.name, err, c.stderr.String())
	}
	c.cmd, c.session = cmd, session
	t.Cleanup(func() { session.Close() })
	j.bind(c)
	contextName := j.receiving(c)
	if !messageCanonicalChatContext(contextName) {
		t.Fatal("chat context", c.name, contextName, c.stderr.String())
	}
	if c.context != "" && contextName != c.context {
		t.Fatal("the same chat came back under another context", c.name, c.context, contextName)
	}
	c.context = contextName
}

// bind is the host's session-start call. A call before the helper's
// presence is admitted answers unavailable and runs again after settle.
func (j *recordJourney) bind(c *recordChat) {
	t := j.t
	t.Helper()
	tool, args := "oa_chat_start", map[string]any{}
	if c.application == routingClaude {
		args = map[string]any{"chat_title": c.title, "adapter_key": c.adapterKey}
	}
	for deadline := testWaitDeadline(t); ; {
		out, err := c.session.CallTool(j.ctx, &mcp.CallToolParams{Name: tool, Arguments: args, Meta: c.meta})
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
		if time.Now().After(deadline) {
			t.Fatal(tool, c.name, answer, out, err, c.stderr.String())
		}
		j.settle(c)
	}
}

// receiving is the bound chat's context once its receiving inbox is open.
func (j *recordJourney) receiving(c *recordChat) string {
	j.t.Helper()
	for deadline := testWaitDeadline(j.t); ; {
		if w := j.watch(c, nil); w.Context != "" {
			return w.Context
		}
		if time.Now().After(deadline) {
			j.t.Fatal("receiving inbox never opened", c.name, c.stderr.String())
		}
		j.settle(c)
	}
}

// stop ends the chat's process: a closed host for Claude, a kill by PID for
// Codex's helper.
func (j *recordJourney) stop(c *recordChat, kill bool) {
	j.t.Helper()
	if kill {
		if err := c.cmd.Process.Kill(); err != nil {
			j.t.Fatal(err)
		}
	}
	c.session.Close()
}

// call returns one tool's JSON answer and its text. An unavailable or
// unknown answer is the passing state of a helper that re-admits its chat:
// the call runs again after the helper's next state change. A definite
// refusal fails the journey.
func (j *recordJourney) call(c *recordChat, tool string, args map[string]any) (map[string]any, string) {
	t := j.t
	t.Helper()
	for deadline := testWaitDeadline(t); ; {
		result, text := j.callOnce(c, tool, args)
		if result["outcome"] != "unavailable" && result["outcome"] != "unknown" {
			return result, text
		}
		if time.Now().After(deadline) {
			t.Fatal(tool, c.name, "stayed unavailable", text, c.stderr.String())
		}
		j.settle(c)
	}
}

// recordJourneyAskAgain is the pause before Claude's helper is asked again. It ends
// no wait: the test's own deadline does.
const recordJourneyAskAgain = 50 * time.Millisecond

// settle waits for the helper's next state change, which it reports in a
// line; Claude's helper is asked again after a moment too. It calls no
// message tool: a body read here takes the message a later step waits for.
func (j *recordJourney) settle(c *recordChat) {
	var again <-chan time.Time
	if c.application == routingClaude {
		again = time.After(recordJourneyAskAgain)
	}
	select {
	case <-c.stderr.lines:
	case <-again:
	case <-j.ctx.Done():
		j.t.Fatal(c.name, "made no progress", c.stderr.String())
	}
}

func (j *recordJourney) callOnce(c *recordChat, tool string, args map[string]any) (map[string]any, string) {
	t := j.t
	t.Helper()
	out, err := c.session.CallTool(j.ctx, &mcp.CallToolParams{Name: tool, Arguments: args, Meta: c.meta})
	if err != nil || out.IsError {
		t.Fatal(tool, c.name, out, err, c.stderr.String())
	}
	var text []string
	for _, content := range out.Content {
		if value, ok := content.(*mcp.TextContent); ok {
			text = append(text, value.Text)
		}
	}
	var result map[string]any
	if out.StructuredContent != nil {
		encoded, _ := json.Marshal(out.StructuredContent)
		_ = json.Unmarshal(encoded, &result)
	} else if len(text) != 0 {
		_ = json.Unmarshal([]byte(text[0]), &result)
	}
	if result == nil {
		t.Fatal(tool, c.name, "answered no JSON", text)
	}
	return result, strings.Join(text, "\n")
}

type recordWatch struct {
	Outcome    string `json:"outcome"`
	Context    string `json:"context"`
	Revision   string `json:"revision"`
	Wake       string `json:"wake"`
	WakeTicket string `json:"wake_ticket"`
	Unread     *int64 `json:"unread"`
}

func (w recordWatch) unread() int64 {
	if w.Unread == nil {
		return 0
	}
	return *w.Unread
}

// watch is the host adapter's headers read.
func (j *recordJourney) watch(c *recordChat, args map[string]any) recordWatch {
	t := j.t
	t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	if _, ok := args["wait_ms"]; !ok {
		args["wait_ms"] = 0
	}
	if c.adapterKey != "" {
		args["adapter_key"] = c.adapterKey
	}
	_, text := j.call(c, "oa_messages_watch", args)
	var w recordWatch
	if err := json.Unmarshal([]byte(strings.SplitN(text, "\n", 2)[0]), &w); err != nil || w.Outcome != "page" {
		t.Fatal("watch", c.name, text, err, c.stderr.String())
	}
	return w
}

// send is one note to the receiver's chat, named by its context. A person's turn
// starts Claude's sends, as the person asks Claude to message Codex.
func (j *recordJourney) send(from, to *recordChat, step string) string {
	t := j.t
	t.Helper()
	if from.application == routingClaude {
		j.watch(from, map[string]any{"turn": "person"})
	}
	j.notes++
	body := fmt.Sprintf("Journey note %d (%s) from %s.", j.notes, step, from.name)
	result, text := j.call(from, "oa_messages_send", map[string]any{"receiver": to.name, "context": to.context, "kind": "note", "body": body, "idempotency_key": fmt.Sprintf("record-journey-%d", j.notes)})
	if result["outcome"] != "sent" || result["context"] != to.context {
		t.Fatal(step, from.name, "did not reach the known", to.name, "chat", result, text)
	}
	next := "its reply comes to this chat by itself"
	if result["wake_blocked"] != nil {
		next = "sees it at its next turn"
	}
	if !strings.Contains(text, next) {
		t.Fatal(step, "receipt does not say what comes next", text)
	}
	return body
}

// read is the model's oa_messages_wait: one page with exactly the expected
// message, which the unread count announced, and then an empty page.
func (j *recordJourney) read(c *recordChat, body string) {
	t := j.t
	t.Helper()
	var page struct {
		Outcome  string `json:"outcome"`
		Messages []struct {
			Header struct {
				MessageID string `json:"message_id"`
			} `json:"header"`
			Body string `json:"body"`
		} `json:"messages"`
	}
	decode := func(result map[string]any) {
		t.Helper()
		encoded, _ := json.Marshal(result)
		page.Messages = nil
		if err := json.Unmarshal(encoded, &page); err != nil || page.Outcome != "page" {
			t.Fatal("wait", c.name, string(encoded), err)
		}
	}
	if unread := j.watch(c, nil).unread(); unread != 1 {
		t.Fatal(c.name, "unread count before the read", unread)
	}
	result, _ := j.call(c, "oa_messages_wait", map[string]any{"wait_ms": 0})
	decode(result)
	if len(page.Messages) != 1 || page.Messages[0].Body != body {
		t.Fatal(c.name, "page does not hold exactly the new message", page.Messages, body)
	}
	id := page.Messages[0].Header.MessageID
	if prior, ok := j.seen[id]; ok {
		t.Fatal(c.name, "read a message a second time", id, prior)
	}
	j.seen[id] = body
	if unread := j.watch(c, nil).unread(); unread != 0 {
		t.Fatal(c.name, "unread count after the read", unread)
	}
	result, _ = j.call(c, "oa_messages_wait", map[string]any{"wait_ms": 0})
	decode(result)
	if len(page.Messages) != 0 {
		t.Fatal(c.name, "the next page repeated a read message", page.Messages)
	}
}

// wokenOnce is Claude's Mod at a turn boundary: it long-polls the headers
// until the runtime offers a wake, reserves it, and then finds it offered
// no more.
func (j *recordJourney) wokenOnce(c *recordChat) {
	t := j.t
	t.Helper()
	w := j.watch(c, nil)
	for deadline := testWaitDeadline(t); w.Wake == ""; {
		if time.Now().After(deadline) {
			t.Fatal(c.name, "was never offered a wake", c.stderr.String())
		}
		w = j.watch(c, map[string]any{"revision": w.Revision, "wait_ms": 20000})
	}
	reserved := j.watch(c, map[string]any{"reserve_wake": w.Wake})
	if reserved.WakeTicket == "" {
		t.Fatal(c.name, "reserved no pointer for an offered wake", reserved)
	}
	if again := j.watch(c, nil); again.Wake != "" {
		t.Fatal(c.name, "was offered the same wake twice", again)
	}
}

// queuedOnce waits for the Codex receiver's queued pointer.
func (j *recordJourney) queuedOnce(c *recordChat) {
	t := j.t
	t.Helper()
	select {
	case <-c.stderr.queued:
	case <-j.ctx.Done():
		t.Fatal(c.name, "was never woken", c.stderr.String())
	}
	if extra := len(c.stderr.queued); extra != 0 {
		t.Fatal(c.name, "was woken more than once for one message", extra)
	}
}

func (j *recordJourney) claudeToCodex(claude, codex *recordChat, step string) {
	j.t.Helper()
	body := j.send(claude, codex, step)
	j.queuedOnce(codex)
	j.read(codex, body)
}

func (j *recordJourney) codexToClaude(codex, claude *recordChat, step string) {
	j.t.Helper()
	body := j.send(codex, claude, step)
	j.wokenOnce(claude)
	j.read(claude, body)
}

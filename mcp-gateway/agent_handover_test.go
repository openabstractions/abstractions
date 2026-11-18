package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/nativecli"
)

// chatSendRuntime is the chaos runtime with typed chat sending and native
// Prepare, so a helper bound to its chat can Send in both forms. forbid
// refuses it as a denied image is; uncertain answers that many Sends unknown.
type chatSendRuntime struct {
	*chaosRuntime
	mu        sync.Mutex
	sent      []msg.ChatSendRequest
	uncertain int
	// queue records the wakes a Codex composition queues; nil discards them.
	queue *chaosQueue
}

func (r *chatSendRuntime) SendChat(_, _ string, request msg.ChatSendRequest) (msg.SendResult, error) {
	r.actions.Add(1)
	if err := r.fault(); err != nil {
		return msg.SendResult{}, err
	}
	r.chaosRuntime.mu.Lock()
	forbid := r.forbid
	r.chaosRuntime.mu.Unlock()
	if forbid {
		return msg.SendResult{Outcome: msg.OutcomeForbidden}, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, request)
	if r.uncertain > 0 {
		r.uncertain--
		return msg.SendResult{Outcome: msg.OutcomeUnknown}, nil
	}
	return msg.SendResult{Outcome: msg.OutcomeSent, MessageID: "handover-message"}, nil
}

func (r *chatSendRuntime) Prepare(_, _ string, request msg.PrepareRequest) (msg.PrepareResult, error) {
	r.actions.Add(1)
	r.mu.Lock()
	n := len(r.sent)
	r.mu.Unlock()
	return msg.PrepareResult{Outcome: msg.OutcomePage, SendRequest: &msg.SendRequest{To: "app:receiver", Context: "target", Kind: msg.KindNote,
		Subject: request.Subject, Body: request.Body, IdempotencyKey: fmt.Sprintf("prepared-%d", n), ExpiresUnixMs: time.Now().Add(time.Minute).UnixMilli()}}, nil
}

func (r *chatSendRuntime) sends() []msg.ChatSendRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]msg.ChatSendRequest(nil), r.sent...)
}

// serveFixtureComposition runs the production helper composition for
// application on transport against runtime until ctx ends or the transport
// closes, with its lifecycle record in dir.
func serveFixtureComposition(ctx context.Context, runtime *chatSendRuntime, application string, index int, dir string, transport mcp.Transport) error {
	program, err := os.Executable()
	if err != nil {
		return err
	}
	diagnostic := newAgentDiagnostic(ctx, dir, program)
	if diagnostic == nil {
		return fmt.Errorf("lifecycle record unavailable")
	}
	defer diagnostic.close()
	ctx = context.WithValue(ctx, agentDiagnosticKey{}, diagnostic)
	contextName := fmt.Sprintf("native-%032x", index+1)
	status := &messagesInboxStatus{admission: new(agentToolAdmission)}
	native := func(context.Context) (nativeMessages, error) { return runtime, nil }
	backend, err := bindMessagesBackendStatus(new(chaosBackend), application, "", contextName, native, true)
	if err != nil {
		return err
	}
	backend.(*messagesBackend).status = status
	configureInertChatPresence(backend.(*messagesBackend), runtime.chaosRuntime)
	queue := runtime.queue
	if queue == nil {
		queue = new(chaosQueue)
	}
	return serveAgentConnection(ctx, func(ctx context.Context) {
		superviseAgentPresence(ctx, func(ctx context.Context, ready func(string), readmit bool, stop func()) error {
			return agentPresenceAttempt(ctx, runtime.chaosRuntime, func(context.Context) nativeMessages { return runtime }, application, contextName, ready, status, readmit, stop)
		}, status, time.After, time.Now)
	}, backend, func(ctx context.Context, b gateway.Backend) error {
		server, err := newGatewayServer(b, false)
		if err != nil {
			return err
		}
		return runNativeMCPServerTransport(ctx, server, b, dir, queue.driver(runtime.chaosRuntime), func(context.Context, func(context.Context, string) ([]byte, error)) (codexReceiverCLI, func() error, error) {
			return chaosCLI{}, func() error { return nil }, nil
		}, transport)
	})
}

// serveHandoverComposition serves one composition of application with its
// state under base until ctx ends; done closes after it returned.
func serveHandoverComposition(t *testing.T, base, application string, ctx context.Context, runtime *chatSendRuntime, index int, transport mcp.Transport, finish func()) <-chan struct{} {
	t.Helper()
	dir := filepath.Join(base, fmt.Sprintf("state-%d", index))
	if err := privatedir.Ensure(dir); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := serveFixtureComposition(ctx, runtime, application, index, dir, transport); err != nil && ctx.Err() == nil {
			t.Logf("composition %d ended: %v", index, err)
		}
		if finish != nil {
			finish()
		}
	}()
	return done
}

// hostRecord keeps every line the host receives, to prove replayed answers
// never reach it.
type hostRecord struct {
	mu    sync.Mutex
	lines bytes.Buffer
	out   io.Writer
}

func (h *hostRecord) Write(p []byte) (int, error) {
	h.mu.Lock()
	h.lines.Write(p)
	h.mu.Unlock()
	return h.out.Write(p)
}

func (h *hostRecord) text() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lines.String()
}

type handoverHost struct {
	t        *testing.T
	base     string
	session  *mcp.ClientSession
	stdio    *agentStdio
	record   *hostRecord
	moved    atomic.Bool
	mu       sync.Mutex
	launches int
	stopped  int
	served   []<-chan struct{}
	// launchErr, when set, answers the launch numbered n instead of a
	// successor.
	launchErr func(n int) error
}

func (h *handoverHost) launched() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.launches
}

// startHandoverHost connects one host session to a Claude helper on old,
// whose source context is numbered index. A launched successor is a fresh
// composition on fresh.
func startHandoverHost(t *testing.T, old, fresh *chatSendRuntime, index int, protocol string) *handoverHost {
	t.Helper()
	return startAgentHandoverHost(t, "oa-claude-integration", old, fresh, index, protocol)
}

// startAgentHandoverHost is startHandoverHost for a helper of application.
// The successor of the launch numbered n keeps its state in successorState(n).
func startAgentHandoverHost(t *testing.T, application string, old, fresh *chatSendRuntime, index int, protocol string) *handoverHost {
	t.Helper()
	return startAgentHandoverHostWith(t, application, old, fresh, index, protocol, false)
}

// startAgentHandoverHostWith is startAgentHandoverHost; routed serves the
// old composition as main does, with the moved-image route reading its stdio.
func startAgentHandoverHostWith(t *testing.T, application string, old, fresh *chatSendRuntime, index int, protocol string, routed bool) *handoverHost {
	t.Helper()
	// Every composition's state is under base, which is removed last.
	base := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	fromHost, toHelper := io.Pipe()
	fromHelper, toHost := io.Pipe()
	h := &handoverHost{t: t, base: base, record: &hostRecord{out: toHost}}
	launch := func(context.Context) (*agentSuccessor, error) {
		h.mu.Lock()
		h.launches++
		n := index + 100*h.launches
		refuse := h.launchErr
		launches := h.launches
		h.mu.Unlock()
		if refuse != nil {
			if err := refuse(launches); err != nil {
				return nil, err
			}
		}
		successorIn, toSuccessor := io.Pipe()
		fromSuccessor, successorOut := io.Pipe()
		run, stop := context.WithCancel(ctx)
		done := serveHandoverComposition(t, base, application, run, fresh, n, guardedStdio(successorIn, successorOut, nil), func() { successorOut.Close() })
		h.mu.Lock()
		h.served = append(h.served, done)
		h.mu.Unlock()
		return &agentSuccessor{in: toSuccessor, out: fromSuccessor, stop: func() {
			h.mu.Lock()
			h.stopped++
			h.mu.Unlock()
			toSuccessor.Close()
			stop()
		}}, nil
	}
	h.stdio = newAgentStdio(fromHost, h.record, nil, launch)
	h.stdio.codex = application == "oa-codex-integration"
	served := ctx
	if routed {
		served = withAgentStdio(ctx, h.stdio)
	}
	// The old composition ending closes its end of the host relay, as the
	// helper process exiting does, so host lines fail instead of waiting for
	// a reader that is gone.
	h.served = append(h.served, serveHandoverComposition(t, base, application, served, old, index, h.stdio.transport(), func() { _ = h.stdio.localIn.Close() }))
	options := new(mcp.ClientSessionOptions)
	options.ProtocolVersion = protocol
	// The initialize is bounded by the test, so a composition that ended
	// early fails the test with its logged error.
	connect, connected := context.WithTimeout(ctx, testBound(t))
	session, err := mcp.NewClient(&mcp.Implementation{Name: "claude-code", Version: "1"}, nil).Connect(connect, &mcp.IOTransport{Reader: fromHelper, Writer: toHelper}, options)
	connected()
	if err != nil {
		t.Fatal("initialize", err)
	}
	// The host closes stdio, then every composition ends before base goes.
	t.Cleanup(func() {
		_ = session.Close()
		cancel()
		h.mu.Lock()
		served := append([]<-chan struct{}(nil), h.served...)
		h.mu.Unlock()
		for _, done := range served {
			select {
			case <-done:
			case <-time.After(testBound(t)):
				t.Error("a composition did not end")
			}
		}
	})
	h.session = session
	return h
}

// adopt makes h this process's helper stdio, whose image moves when h.moved
// is set, as main's composition does.
func (h *handoverHost) adopt() {
	h.stdio.imageMoved = h.moved.Load
	setProcessAgentStdio(h.stdio)
	h.t.Cleanup(func() { setProcessAgentStdio(nil) })
}

func (h *handoverHost) call(name string, arguments map[string]any) (*mcp.CallToolResult, string) {
	h.t.Helper()
	return h.callMeta(nil, name, arguments)
}

// callMeta makes one host call with meta as its request metadata.
func (h *handoverHost) callMeta(meta mcp.Meta, name string, arguments map[string]any) (*mcp.CallToolResult, string) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testBound(h.t))
	defer cancel()
	out, err := h.session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: arguments, Meta: meta})
	if err != nil {
		h.t.Fatalf("tool %s: the host connection failed: %v", name, err)
	}
	text := ""
	for _, content := range out.Content {
		text += content.(*mcp.TextContent).Text + "\n"
	}
	return out, text
}

func (h *handoverHost) send(key string) (*mcp.CallToolResult, string) {
	return h.call(gateway.ToolMessagesSend, map[string]any{
		"to": "app:receiver", "context": "target", "kind": "note", "subject": "handover", "body": "inert fixture",
		"idempotency_key": key, "expires_unix_ms": time.Now().Add(time.Minute).UnixMilli(),
	})
}

// sendWithin retries a Send until it is sent, as a model retries. Host load
// sets the pace; the test's deadline bounds the wait.
func (h *handoverHost) sendWithin(key string) {
	h.t.Helper()
	within := testBound(h.t)
	deadline := time.Now().Add(within)
	for {
		out, text := h.send(key)
		var result struct{ Outcome string }
		if !out.IsError && json.Unmarshal([]byte(out.Content[0].(*mcp.TextContent).Text), &result) == nil && result.Outcome == "sent" {
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("no Send within %v; last: %s", within, text)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// refusedWithin waits until a Send answers refused, within the test's
// deadline.
func (h *handoverHost) refusedWithin(key string) {
	h.t.Helper()
	within := testBound(h.t)
	deadline := time.Now().Add(within)
	for {
		out, text := h.send(key)
		if out.IsError && strings.Contains(text, agentToolRefused) {
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatal("the helper was not refused", text)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (h *handoverHost) bindChat() map[string]string {
	h.t.Helper()
	out, text := h.call(claudeSessionStartTool, map[string]any{"chat_title": "handover"})
	var binding map[string]string
	if out.IsError || json.Unmarshal([]byte(out.Content[0].(*mcp.TextContent).Text), &binding) != nil || binding["outcome"] != "observed" {
		h.t.Fatal("host session binding failed", text)
	}
	return binding
}

// moveImage is Setup publishing over this helper: its image moves aside and
// the runtime denies the process from then on.
func (h *handoverHost) moveImage(old *chatSendRuntime) {
	h.moved.Store(true)
	old.set(func(r *chaosRuntime) { r.forbid = true })
	old.restart(false)
}

func newChatSendRuntime() *chatSendRuntime { return &chatSendRuntime{chaosRuntime: newChaosRuntime()} }

func allocationsOf(r *chatSendRuntime) []chaosAllocationCall {
	r.chaosRuntime.mu.Lock()
	defer r.chaosRuntime.mu.Unlock()
	return append([]chaosAllocationCall(nil), r.allocations...)
}

// Owner R20, 2026-11-09: a connector update published over the running Claude
// helper; Windows then named it by its moved image, the runtime denied it, and
// the helper's canonical receiver ended (last_loss inbox_ended). Messages
// stayed refused for hours until Claude Code restarted. The helper now hands
// the same host connection to the published connector: a later Send succeeds
// on the same MCP session, with the chat still bound. A host on a protocol
// with initialize has it replayed; a later protocol carries no session.
func TestAgentHandoverMovedHelperKeepsHostSessionAndChat(t *testing.T) {
	for _, protocol := range []string{"2025-06-18", ""} {
		t.Run("protocol="+protocol, func(t *testing.T) {
			shortenAgentTiming(t)
			t.Setenv("CLAUDE_CODE_SESSION_ID", "local_handover_session")
			old, fresh := newChatSendRuntime(), newChatSendRuntime()
			h := startHandoverHost(t, old, fresh, 1, protocol)
			h.adopt()
			h.stdio.recMu.Lock()
			initialized := h.stdio.initialize != nil
			h.stdio.recMu.Unlock()
			if initialized != (protocol != "") {
				t.Fatal("initialize recording does not follow the host protocol", protocol, initialized)
			}
			before := h.bindChat()
			h.sendWithin("before-update")
			if len(old.sends()) != 1 || old.sends()[0].ReturnContext != before["context"] {
				t.Fatal("bound helper did not send from its chat", old.sends(), before)
			}
			h.moveImage(old)
			h.refusedWithin("while-moved")
			// What the moved-image check and middleware start.
			if !requestAgentHandover(testCaller(t), h.stdio) {
				t.Fatal("a moved helper could not hand over")
			}
			h.sendWithin("after-update")
			sent := fresh.sends()
			if len(sent) != 1 || sent[0].ReturnContext != before["context"] || sent[0].Request.IdempotencyKey != "after-update" {
				t.Fatal("the successor did not send from the same chat", sent, before)
			}
			if len(old.sends()) != 1 || h.launched() != 1 || !h.stdio.handedOver() {
				t.Fatal("handover reran or the old helper sent", old.sends(), h.launched())
			}
			if allocations := allocationsOf(fresh); len(allocations) == 0 || allocations[0].binding.ChatID != "local_handover_session" {
				t.Fatal("the successor did not bind the host's chat", allocations)
			}
			if strings.Contains(h.record.text(), agentHandoverID) {
				t.Fatal("a replayed answer reached the host")
			}
			// The host lists the successor's tools and schemas again. The
			// handover writes that notice after it starts relaying the
			// successor, so the Send's answer can reach the host first.
			for deadline := time.Now().Add(testBound(t)); !strings.Contains(h.record.text(), `"method":"notifications/tools/list_changed"`); time.Sleep(10 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the handover did not tell the host its tools changed")
				}
			}
			// The host's own later binding and reads go to the successor.
			if after := h.bindChat(); after["context"] != before["context"] {
				t.Fatal("the successor changed the chat", before, after)
			}
		})
	}
}

func TestAgentParkedHandoverKeepsRetainedHostChat(t *testing.T) {
	shortenAgentTiming(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "local_parked_handover")
	old, fresh := newChatSendRuntime(), newChatSendRuntime()
	h := startHandoverHost(t, old, fresh, 1, "")
	h.adopt()
	before := h.bindChat()
	h.sendWithin("before-parked-handover")
	h.stdio.setParkedRecovery(new(agentToolAdmission), true)
	h.moveImage(old)
	ctx := testCaller(t)
	if requestAgentHandover(ctx, h.stdio) || !errors.Is(h.stdio.awaitSuccessor(ctx), errAgentHandoverRefused) || h.launched() != 0 {
		t.Fatal("an ordinary tool call started a parked handover", h.launched())
	}
	// This fixture supplies the new runtime and successor. The production
	// notification and exact published-image proof are tested separately.
	if err := h.stdio.transferToSuccessor(ctx, true); err != nil {
		t.Fatal(err)
	}
	h.sendWithin("after-parked-handover")
	if after := h.bindChat(); after["context"] != before["context"] {
		t.Fatal("the parked handover changed the host's canonical chat", before, after)
	}
}

// B2: a newer helper process claimed the chat, so the runtime ended this
// helper's claim. Its image moving later hands nothing over: the newer
// instance keeps the chat.
func TestAgentHandoverAfterNewerChatOwnerIsFenced(t *testing.T) {
	shortenAgentTiming(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "local_newer_owner")
	shared, fresh := newChatSendRuntime(), newChatSendRuntime()
	older := startHandoverHost(t, shared, fresh, 1, "")
	older.adopt()
	before := older.bindChat()
	older.sendWithin("older")
	newer := startHandoverHost(t, shared, newChatSendRuntime(), 2, "")
	if after := newer.bindChat(); after["context"] != before["context"] {
		t.Fatal("the newer helper bound another chat", before, after)
	}
	deadline := time.Now().Add(testBound(t))
	for {
		older.stdio.recMu.Lock()
		fenced := older.stdio.fenced
		older.stdio.recMu.Unlock()
		if fenced {
			break
		}
		older.wait()
		if time.Now().After(deadline) {
			t.Fatal("the replaced helper's ended claim did not fence handover")
		}
		time.Sleep(25 * time.Millisecond)
	}
	older.moveImage(newChatSendRuntime())
	if requestAgentHandover(testCaller(t), older.stdio) || !errors.Is(older.stdio.awaitSuccessor(testCaller(t)), errAgentHandoverRefused) || older.launched() != 0 {
		t.Fatal("a replaced helper handed its connection over", older.launched())
	}
	newer.sendWithin("newer")
	if sent := shared.sends(); sent[len(sent)-1].ReturnContext != before["context"] {
		t.Fatal("the newer instance lost the chat", sent)
	}
}

// outcomeOf reads a tool result's first text as an outcome record.
func outcomeOf(out *mcp.CallToolResult) string {
	var result struct{ Outcome string }
	if len(out.Content) == 0 || json.Unmarshal([]byte(out.Content[0].(*mcp.TextContent).Text), &result) != nil {
		return ""
	}
	return result.Outcome
}

func (h *handoverHost) wait() {
	h.call(gateway.ToolMessagesWait, map[string]any{"wait_ms": 0})
}

// B2: the host retired its session binding; a later start is refused by the
// retired helper and nothing is replayed to a successor.
func TestAgentHandoverRetiredBindingIsNotReplayed(t *testing.T) {
	shortenAgentTiming(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "local_retired")
	old, fresh := newChatSendRuntime(), newChatSendRuntime()
	h := startHandoverHost(t, old, fresh, 1, "")
	h.adopt()
	binding := h.bindChat()
	if out, text := h.call(claudeSessionEndTool, map[string]any{"child_instance": binding["child_instance"], "session_id": binding["session_id"], "retire": true}); out.IsError {
		t.Fatal("retire failed", text)
	}
	if out, _ := h.call(claudeSessionStartTool, map[string]any{"chat_title": "again"}); !out.IsError {
		t.Fatal("a retired helper bound again")
	}
	h.moveImage(old)
	if h.stdio.awaitSuccessor(testCaller(t)) != nil || h.launched() != 1 {
		t.Fatal("the moved helper did not hand over", h.launched())
	}
	time.Sleep(300 * time.Millisecond)
	if allocations := allocationsOf(fresh); len(allocations) != 0 {
		t.Fatal("a retired binding was replayed", allocations)
	}
}

// B2: a final refusal while the image is current is the runtime's word on
// this program (the person removed this app's messaging). A later move
// hands nothing over, and Send keeps answering refused.
func TestAgentHandoverFinalRefusalOfCurrentImageFences(t *testing.T) {
	shortenAgentTiming(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "local_final_session")
	old, fresh := newChatSendRuntime(), newChatSendRuntime()
	h := startHandoverHost(t, old, fresh, 1, "")
	h.adopt()
	h.bindChat()
	h.sendWithin("before-revoke")
	old.set(func(r *chaosRuntime) { r.forbid = true })
	old.restart(false)
	h.refusedWithin("after-revoke")
	h.moved.Store(true)
	if requestAgentHandover(testCaller(t), h.stdio) || !errors.Is(h.stdio.awaitSuccessor(testCaller(t)), errAgentHandoverRefused) {
		t.Fatal("a fenced helper tried a handover")
	}
	h.refusedWithin("after-move")
	time.Sleep(200 * time.Millisecond)
	if h.launched() != 0 || h.stdio.handedOver() || len(fresh.sends()) != 0 {
		t.Fatal("a final refusal was handed over", h.launched())
	}
}

// Owner, 0.9.0-preview.20261206.5 over 20261205: the first Claude call after
// the update answered "Restart Claude to use the updated connector." A
// background handover had failed before the update committed the connector's
// enrollment, and its 30-second retry delay refused the call. A call that reaches the
// moved helper now waits by its own deadline, through a pending publication,
// and the successor answers it on the same MCP session.
func TestAgentHandoverCallDuringUpdateIsServedBySuccessor(t *testing.T) {
	if runtime.GOOS != "windows" {
		// macOS and Linux publish an update as a new helper beside the
		// running one, whose calls stay local (moved_image_other.go).
		t.Skip("a moved helper image routes calls on Windows only")
	}
	shortenAgentTiming(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "local_call_during_update")
	old, fresh := newChatSendRuntime(), newChatSendRuntime()
	h := startAgentHandoverHostWith(t, "oa-claude-integration", old, fresh, 1, "2025-06-18", true)
	h.adopt()
	before := h.bindChat()
	h.sendWithin("before-update")
	published := make(chan struct{})
	h.mu.Lock()
	h.launchErr = func(n int) error {
		switch n {
		case 1:
			return errors.New("handover: the runtime did not read this connector's enrollment: unavailable")
		case 2:
			select {
			case <-published:
				return nil
			default:
				return errAgentPublicationPending
			}
		}
		return nil
	}
	h.mu.Unlock()
	h.moveImage(old)
	// The native watch's background attempt fails.
	if err := h.stdio.handOver(testCaller(t)); err == nil {
		t.Fatal("the early handover did not fail")
	}
	type answer struct {
		out  *mcp.CallToolResult
		text string
	}
	answered := make(chan answer, 1)
	go func() {
		out, text := h.send("during-update")
		answered <- answer{out, text}
	}()
	// The call's own attempt finds the publication pending and waits.
	for deadline := time.Now().Add(testBound(t)); h.launched() < 2; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the call did not try the handover", h.launched())
		}
	}
	select {
	case got := <-answered:
		t.Fatal("the call answered before the connector was published", got.text)
	default:
	}
	// Setup publishes the connector; the native watch reports the change.
	h.mu.Lock()
	h.launchErr = func(n int) error {
		if n == 1 {
			return errors.New("handover: the runtime did not read this connector's enrollment: unavailable")
		}
		return nil
	}
	h.mu.Unlock()
	close(published)
	h.stdio.noteChange()
	var got answer
	select {
	case got = <-answered:
	case <-time.After(testBound(t)):
		t.Fatal("the waiting call was not answered")
	}
	if got.out.IsError || outcomeOf(got.out) != "sent" || strings.Contains(got.text, "Restart") || strings.Contains(got.text, agentHandoverSentence) {
		t.Fatal("the call during the update was not served by the successor", got.text)
	}
	sent := fresh.sends()
	if len(sent) != 1 || sent[0].Request.IdempotencyKey != "during-update" || sent[0].ReturnContext != before["context"] || len(old.sends()) != 1 {
		t.Fatal("the successor did not send from the same chat", sent, old.sends())
	}
	if !h.stdio.handedOver() || h.launched() != 3 || strings.Contains(h.record.text(), agentHandoverID) {
		t.Fatal("handover state after the call", h.launched(), h.stdio.handedOver())
	}
}

// B4: a one-call Send the old helper left uncertain is answered by the relay
// after the handover: the successor cannot reconcile it, so the identical
// retry sends nothing again.
func TestAgentHandoverUncertainSendIsNotSentTwice(t *testing.T) {
	shortenAgentTiming(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "local_uncertain")
	old, fresh := newChatSendRuntime(), newChatSendRuntime()
	h := startHandoverHost(t, old, fresh, 1, "")
	h.adopt()
	h.bindChat()
	h.sendWithin("warm")
	old.mu.Lock()
	old.uncertain = 1
	old.mu.Unlock()
	oneCall := map[string]any{"receiver": "Codex", "body": "only once", "subject": "once"}
	if out, text := h.call(gateway.ToolMessagesSend, oneCall); outcomeOf(out) != "unknown" {
		t.Fatal("the send was not uncertain", text)
	}
	h.moveImage(old)
	if h.stdio.awaitSuccessor(testCaller(t)) != nil {
		t.Fatal("no handover")
	}
	before := len(fresh.sends())
	out, text := h.call(gateway.ToolMessagesSend, oneCall)
	if out.IsError || outcomeOf(out) != "unknown" || !strings.Contains(text, agentHandoverSendSentence) {
		t.Fatal("the retry was not answered as unknown", text)
	}
	if len(fresh.sends()) != before || len(old.sends()) != 2 {
		t.Fatal("the uncertain send was sent again", fresh.sends(), old.sends())
	}
	// Another Send goes to the successor.
	if out, text := h.call(gateway.ToolMessagesSend, map[string]any{"receiver": "Codex", "body": "a new one"}); outcomeOf(out) != "sent" || len(fresh.sends()) != before+1 {
		t.Fatal("a new send did not reach the successor", text)
	}
}

// A switch whose successor is slow to start holds no host line. The host's
// ping, its tools/list and the end of its stdin reach the old helper while
// the launch runs, and the switch then ends with the host.
func TestAgentHandoverSlowSwitchPassesHostLinesAndEnd(t *testing.T) {
	shortenAgentTiming(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "local_slow_switch")
	old, fresh := newChatSendRuntime(), newChatSendRuntime()
	h := startHandoverHost(t, old, fresh, 1, "")
	h.adopt()
	h.bindChat()
	launching, release := make(chan struct{}), make(chan struct{})
	h.mu.Lock()
	h.launchErr = func(int) error {
		close(launching)
		<-release
		return nil
	}
	h.mu.Unlock()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	switched := make(chan error, 1)
	go func() { switched <- h.stdio.handOver(context.Background()) }()
	select {
	case <-launching:
	case <-time.After(testBound(t)):
		t.Fatal("the switch did not start its successor")
	}
	ctx, cancel := context.WithTimeout(testCaller(t), testBound(t))
	defer cancel()
	if err := h.session.Ping(ctx, nil); err != nil {
		t.Fatal("a ping during the switch was not answered", err)
	}
	if _, err := h.session.ListTools(ctx, nil); err != nil {
		t.Fatal("tools/list during the switch was not answered", err)
	}
	_ = h.session.Close()
	select {
	case <-h.stdio.hostDone:
	case <-time.After(testBound(t)):
		t.Fatal("the host's end did not reach the old helper during the switch")
	}
	close(release)
	select {
	case err := <-switched:
		if err == nil || h.stdio.handedOver() {
			t.Fatal("the switch took a connection whose host had ended", err)
		}
	case <-time.After(testBound(t)):
		t.Fatal("the switch did not end with the host")
	}
}

// A successor that refuses the host's initialize every time is stopped once.
// Its exit does not start another. The waiting call tries again only after a
// native change, and its own deadline ends it.
func TestAgentHandoverRefusingSuccessorIsNotRelaunchedOnItsExit(t *testing.T) {
	var launches atomic.Int32
	launch := func(context.Context) (*agentSuccessor, error) {
		launches.Add(1)
		successorIn, toSuccessor := io.Pipe()
		fromSuccessor, successorOut := io.Pipe()
		exited := make(chan struct{})
		go func() {
			defer successorOut.Close()
			line, err := bufio.NewReader(successorIn).ReadBytes('\n')
			var request agentRPC
			if err != nil || json.Unmarshal(line, &request) != nil {
				return
			}
			refusal, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": request.ID, "error": map[string]any{"code": -32600, "message": "refused"}})
			_, _ = successorOut.Write(append(refusal, '\n'))
		}()
		var once sync.Once
		return &agentSuccessor{in: toSuccessor, out: fromSuccessor, exited: exited, retired: exited, stop: func() {
			once.Do(func() { close(exited) })
			_ = successorIn.Close()
		}}, nil
	}
	hostIn, host := io.Pipe()
	defer host.Close()
	s := newAgentStdio(hostIn, io.Discard, nil, launch)
	s.recMu.Lock()
	s.hostSeen = true
	s.initialize = json.RawMessage(`{"protocolVersion":"2025-06-18"}`)
	s.recMu.Unlock()
	caller, cancel := context.WithTimeout(testCaller(t), handoverBindObservation)
	defer cancel()
	if err := s.awaitSuccessor(caller); !errors.Is(err, context.DeadlineExceeded) || s.handedOver() {
		t.Fatal("a refusing successor took the connection", err)
	}
	if n := launches.Load(); n != 1 {
		t.Fatal("the stopped successor's exit started another attempt", n)
	}
}

// A successor that cannot bind the chat is stopped; the old helper keeps the
// host until a later attempt.
func TestAgentHandoverFailedBindingReplayStopsSuccessor(t *testing.T) {
	shortenAgentTiming(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "local_failed_replay")
	old, fresh := newChatSendRuntime(), newChatSendRuntime()
	fresh.set(func(r *chaosRuntime) { r.forbid = true })
	h := startHandoverHost(t, old, fresh, 1, "")
	h.adopt()
	h.bindChat()
	h.moveImage(old)
	// The caller's deadline ends the repeated start of a binding the
	// forbidding runtime never observes.
	caller, cancel := context.WithTimeout(testCaller(t), handoverBindObservation)
	defer cancel()
	if err := h.stdio.handOver(caller); err == nil || h.stdio.handedOver() || h.launched() != 1 {
		t.Fatal("a successor that could not bind took the connection", err)
	}
	h.mu.Lock()
	stopped := h.stopped
	h.mu.Unlock()
	if stopped != 1 {
		t.Fatal("the failed successor was not stopped", stopped)
	}
	if out, text := h.send("still-old"); !out.IsError || strings.Contains(text, agentHandoverSentence) {
		t.Fatal("the old helper did not keep the host", text)
	}
}

// A runtime restart forgets every lease: the same Claude helper re-admits its
// source and its chat with backoff, and a later Send succeeds in the same
// process and MCP session.
func TestAgentClaudeChatReadmitsAfterRuntimeRestart(t *testing.T) {
	shortenAgentTiming(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "local_restart_session")
	runtime := newChatSendRuntime()
	h := startHandoverHost(t, runtime, newChatSendRuntime(), 1, "")
	before := h.bindChat()
	h.sendWithin("before-restart")
	for round := 1; round <= 5; round++ {
		runtime.restart(true)
		if out, _ := h.send(fmt.Sprintf("down-%d", round)); !out.IsError {
			t.Fatal("a Send succeeded while the runtime was down")
		}
		runtime.set(func(r *chaosRuntime) { r.down = false })
		h.sendWithin(fmt.Sprintf("after-restart-%d", round))
	}
	sent := runtime.sends()
	if last := sent[len(sent)-1]; last.ReturnContext != before["context"] || h.launched() != 0 {
		t.Fatal("restart changed the chat or replaced the helper", last, h.launched())
	}
}

func rpcLine(id any, method string, params any) agentRPC {
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	var message agentRPC
	_ = json.Unmarshal(raw, &message)
	return message
}

func resultLine(id any, result *mcp.CallToolResult) []byte {
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	return append(raw, '\n')
}

// The binding a successor receives is the latest start the local helper
// answered observed; an ended association is dropped and a retired one is
// never replayed again. Send answers keep or settle uncertainty.
func TestAgentResultOutcomePreservesMCPDecoding(t *testing.T) {
	for _, test := range []struct {
		name, result string
		outcome      string
		failed       bool
	}{
		{"structured takes precedence", `{"structuredContent":{"outcome":"refused"},"content":[{"text":"{\"outcome\":\"observed\"}"}]}`, "refused", false},
		{"structured error", `{"isError":true,"structuredContent":{"outcome":"observed"}}`, "observed", true},
		{"empty structured falls back", `{"structuredContent":{"outcome":""},"content":[{"text":"{\"outcome\":\"observed\"}"}]}`, "observed", false},
		{"malformed first text", `{"isError":true,"content":[{"text":"{"},{"text":"{\"outcome\":\"observed\"}"}]}`, "", true},
		{"malformed structured rejects envelope", `{"isError":true,"structuredContent":{"outcome":5},"content":[{"text":"{\"outcome\":\"observed\"}"}]}`, "", false},
		{"malformed content rejects envelope", `{"isError":true,"structuredContent":{"outcome":"observed"},"content":[{"text":5}]}`, "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			outcome, failed := agentResultOutcome(json.RawMessage(test.result))
			if outcome != test.outcome || failed != test.failed {
				t.Fatalf("outcome %q, failed %t; want %q, %t", outcome, failed, test.outcome, test.failed)
			}
		})
	}
}

func TestAgentStdioRecordsObservedBindingAndUncertainSends(t *testing.T) {
	s := &agentStdio{starts: map[string]json.RawMessage{}, sends: map[string]string{}, uncertain: map[string]bool{}}
	s.recordHost(rpcLine(1, "initialize", map[string]any{"protocolVersion": "2025-06-18"}))
	s.recordHost(rpcLine(2, "tools/call", map[string]any{"name": claudeSessionStartTool, "arguments": map[string]any{"chat_title": "a"}}))
	if s.binding != nil || !strings.Contains(string(s.initialize), "2025-06-18") {
		t.Fatal("a start was kept before its answer", string(s.binding))
	}
	s.observeLocal(resultLine(2, &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: `{"outcome":"unavailable"}`}}}))
	if s.binding != nil {
		t.Fatal("an unavailable start became the binding")
	}
	s.recordHost(rpcLine("b", "tools/call", map[string]any{"name": claudeSessionStartTool, "arguments": map[string]any{"chat_title": "b"}}))
	s.observeLocal(resultLine("b", &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"outcome":"observed"}`}}}))
	if !strings.Contains(string(s.binding), `"chat_title":"b"`) {
		t.Fatal("an observed start was not kept", string(s.binding))
	}
	s.recordHost(rpcLine(3, "tools/call", map[string]any{"name": claudeSessionEndTool, "arguments": map[string]any{}}))
	if s.binding != nil || s.noReplay {
		t.Fatal("an ended association would be replayed")
	}
	s.recordHost(rpcLine(4, "tools/call", map[string]any{"name": claudeSessionEndTool, "arguments": map[string]any{"retire": true}}))
	s.recordHost(rpcLine(5, "tools/call", map[string]any{"name": claudeSessionStartTool, "arguments": map[string]any{}}))
	s.observeLocal(resultLine(5, &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"outcome":"observed"}`}}}))
	if s.binding != nil || !s.noReplay {
		t.Fatal("a retired association was kept for replay")
	}
	send := map[string]any{"name": gateway.ToolMessagesSend, "arguments": map[string]any{"receiver": "codex", "body": "x"}}
	s.recordHost(rpcLine(6, "tools/call", send))
	s.observeLocal(resultLine(6, &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"outcome":"unknown"}`}, &mcp.TextContent{Text: gateway.SendUncertainLead + "; call again."}}}))
	params, _ := json.Marshal(map[string]any{"name": gateway.ToolMessagesSend, "arguments": map[string]any{"receiver": "Codex", "body": "x"}})
	if !s.uncertainSend(params) {
		t.Fatal("an uncertain one-call send was not kept under its receiver name")
	}
	s.recordHost(rpcLine(7, "tools/call", send))
	s.observeLocal(resultLine(7, &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"outcome":"unavailable","next":"Nothing was sent."}`}}}))
	if s.uncertainSend(params) {
		t.Fatal("a Prepare refusal kept the send uncertain")
	}
}

// A switch that begins between a Send's host line and its call keeps it
// certain: the call waits for the successor and is sent once. A Send the
// local server runs at the switch is uncertain after it, and a late local
// answer still settles it.
func TestAgentStdioSwitchKeepsOnlyRunningSendsUncertain(t *testing.T) {
	s := &agentStdio{starts: map[string]json.RawMessage{}, sends: map[string]string{}, uncertain: map[string]bool{}}
	send := map[string]any{"name": gateway.ToolMessagesSend, "arguments": map[string]any{"receiver": "codex", "body": "pending"}}
	params, _ := json.Marshal(send)
	markPending := func() {
		s.recMu.Lock()
		s.keepPendingSendsUncertainLocked()
		s.recMu.Unlock()
	}
	s.recordHost(rpcLine(1, "tools/call", send))
	markPending()
	if s.uncertainSend(params) {
		t.Fatal("a send that had not run was uncertain after the switch began")
	}
	release := s.sendRunsLocally(params)
	markPending()
	release()
	if !s.uncertainSend(params) {
		t.Fatal("a send running locally at the switch was not kept uncertain")
	}
	s.observeLocal(resultLine(1, &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"outcome":"sent"}`}}}))
	if s.uncertainSend(params) {
		t.Fatal("a late sent answer did not settle the send")
	}
}

func TestAgentHandoverToolListenKeepsAcknowledgedRequest(t *testing.T) {
	const id = 17
	ack := func(id any, tools bool) []byte {
		raw, err := json.Marshal(rpcLine(nil, agentSubscribeAck, map[string]any{
			"_meta":         map[string]any{mcp.MetaKeySubscriptionID: id},
			"notifications": map[string]bool{"toolsListChanged": tools},
		}))
		if err != nil {
			t.Fatal(err)
		}
		return append(raw, '\n')
	}
	s := &agentStdio{}
	s.recordHost(rpcLine(id, agentSubscribeListen, map[string]any{
		"_meta":         map[string]any{"io.modelcontextprotocol/protocolVersion": "2026-07-28"},
		"notifications": map[string]bool{"toolsListChanged": true, "resourcesListChanged": true},
	}))
	s.observeLocal(ack("17", true))
	if listen, ambiguous := s.toolListenLocked(); listen != nil || !ambiguous {
		t.Fatal("an acknowledgment with a differently typed ID was accepted")
	}
	s.observeLocal(ack(id, true))
	listen, ambiguous := s.toolListenLocked()
	if listen == nil || ambiguous {
		t.Fatal("the exact tool subscription was not retained")
	}
	var replay bytes.Buffer
	successor := &agentSuccessor{in: stdoutCloser{&replay}}
	refused := bufio.NewReader(bytes.NewReader(ack(id, false)))
	if err := replayAgentToolListen(testCaller(t), successor, refused, listen, nil); err == nil {
		t.Fatal("the successor's refusal qualified the subscription")
	}
	replay.Reset()
	next := bufio.NewReader(bytes.NewReader(append(ack("17", true), ack(id, true)...)))
	if err := replayAgentToolListen(testCaller(t), successor, next, listen, nil); err != nil {
		t.Fatal(err)
	}
	var sent agentRPC
	if err := json.Unmarshal(replay.Bytes(), &sent); err != nil || sent.Method != agentSubscribeListen || string(sent.ID) != "17" ||
		strings.Contains(string(sent.Params), "resourcesListChanged") || !strings.Contains(string(sent.Params), "2026-07-28") {
		t.Fatalf("replay changed the accepted request: %+v, %v", sent, err)
	}
	var reset agentRPC
	if err := json.Unmarshal(agentToolListReset(listen), &reset); err != nil {
		t.Fatal(err)
	}
	if key, _ := agentToolNotification(reset); key != "17" || reset.Method != "notifications/tools/list_changed" {
		t.Fatalf("reset did not use the acknowledged numeric ID: %+v", reset)
	}
	s.transferredToolListen = "17"
	terminal := []byte(`{"jsonrpc":"2.0","id":17,"result":{}}`)
	if s.observeLocal(terminal) || !agentToolListenReply(terminal, "17") {
		t.Fatal("the old listener can end the successor's request or its own terminal cannot pass")
	}
	s.transferredToolListen = ""
	s.cancelToolListen(rpcLine(nil, "notifications/cancelled", map[string]any{"requestId": id}).Params)
	if listen, ambiguous := s.toolListenLocked(); listen != nil || ambiguous {
		t.Fatal("a cancelled subscription remained eligible for replay")
	}
}

type agentReplayPipeProbe struct {
	io.WriteCloser
	entered, returned chan struct{}
}

func (w agentReplayPipeProbe) Write(p []byte) (int, error) {
	close(w.entered)
	defer close(w.returned)
	return w.WriteCloser.Write(p)
}

func TestAgentHandoverToolListenAbortKeepsLocalRoute(t *testing.T) {
	for _, mode := range []string{"nonreader-cancel", "caller-context", "missing-ack-exit"} {
		t.Run(mode, func(t *testing.T) {
			ctx := testCaller(t)
			fromHost, toHelper := io.Pipe()
			fromHelper, toChild := io.Pipe()
			fromChild, toParent := io.Pipe()
			t.Cleanup(func() {
				_ = toHelper.Close()
				_ = fromHelper.Close()
				_ = toParent.Close()
			})
			probe := agentReplayPipeProbe{WriteCloser: toChild, entered: make(chan struct{}), returned: make(chan struct{})}
			exited := make(chan struct{})
			var stops atomic.Int32
			s := newAgentStdio(fromHost, io.Discard, nil, func(context.Context) (*agentSuccessor, error) {
				return &agentSuccessor{in: probe, out: fromChild, exited: exited, stop: func() {
					stops.Add(1)
					_ = fromHelper.Close()
					_ = toParent.Close()
				}}, nil
			})
			local := make(chan agentRPC, 2)
			localDone := make(chan struct{})
			go func() {
				defer close(localDone)
				lines := bufio.NewScanner(s.localIn)
				for lines.Scan() {
					var frame agentRPC
					if json.Unmarshal(lines.Bytes(), &frame) == nil {
						local <- frame
					}
				}
			}()
			// Close both the fixture's old host and local ends on failure.
			t.Cleanup(func() {
				_ = toHelper.Close()
				_ = s.localIn.Close()
				<-localDone
			})
			childRead := make(chan error, 1)
			if mode == "missing-ack-exit" {
				go func() {
					_, err := bufio.NewReader(fromHelper).ReadString('\n')
					childRead <- err
				}()
			}
			const id = 21
			s.recordHost(rpcLine(id, agentSubscribeListen, map[string]any{
				"_meta":         map[string]string{"io.modelcontextprotocol/protocolVersion": "2026-07-28"},
				"notifications": map[string]bool{"toolsListChanged": true},
			}))
			ack, err := json.Marshal(rpcLine(nil, agentSubscribeAck, map[string]any{
				"_meta":         map[string]any{mcp.MetaKeySubscriptionID: id},
				"notifications": map[string]bool{"toolsListChanged": true},
			}))
			if err != nil {
				t.Fatal(err)
			}
			s.observeLocal(ack)
			caller, cancelCaller := context.WithCancel(ctx)
			defer cancelCaller()
			result := make(chan error, 1)
			go func() { result <- s.handOver(caller) }()
			select {
			case <-probe.entered:
			case <-ctx.Done():
				t.Fatal("the replay never began its actual pipe write")
			}
			if mode == "missing-ack-exit" {
				select {
				case err := <-childRead:
					if err != nil {
						t.Fatal("the child did not take the whole replay", err)
					}
				case <-ctx.Done():
					t.Fatal("the child did not read the replay")
				}
			}
			writeHost := func(frame string) {
				t.Helper()
				written := make(chan error, 1)
				go func() { _, err := io.WriteString(toHelper, frame+"\n"); written <- err }()
				select {
				case err := <-written:
					if err != nil {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal("host input did not resume")
				}
			}
			var want error
			switch mode {
			case "nonreader-cancel":
				want = context.Canceled
				writeHost(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":21}}`)
			case "caller-context":
				want = context.Canceled
				cancelCaller()
			default:
				close(exited)
				want = errAgentReplayExit
			}
			select {
			case err := <-result:
				if !errors.Is(err, want) {
					t.Fatalf("handover ended with %v, want %v", err, want)
				}
			case <-ctx.Done():
				t.Fatal("the blocked replay did not abort")
			}
			select {
			case <-probe.returned:
			default:
				t.Fatal("the handover returned before its replay write joined")
			}
			if s.handedOver() || stops.Load() != 1 {
				t.Fatalf("aborted handover replaced the old route or stopped the child %d times", stops.Load())
			}
			if mode == "nonreader-cancel" {
				select {
				case got := <-local:
					if got.Method != "notifications/cancelled" || string(got.Params) != `{"requestId":21}` {
						t.Fatalf("cancellation did not reach its original owner: %+v", got)
					}
				case <-ctx.Done():
					t.Fatal("the original route did not receive cancellation")
				}
			}
			writeHost(`{"jsonrpc":"2.0","id":22,"method":"tools/list"}`)
			select {
			case got := <-local:
				if got.Method != "tools/list" || string(got.ID) != "22" {
					t.Fatalf("unexpected frame on original route after rollback: %+v", got)
				}
			case <-ctx.Done():
				t.Fatal("the original route stopped receiving after rollback")
			}
		})
	}
}

// A host call during a switch answers at once; a line longer than the limit
// from the successor is dropped.
func TestAgentStdioSwitchingPassesCallsAndLineLimit(t *testing.T) {
	var out bytes.Buffer
	fromHost, local := io.Pipe()
	s := &agentStdio{hostOut: &out, local: local, starts: map[string]json.RawMessage{}, sends: map[string]string{}, uncertain: map[string]bool{}}
	// While the switch launches and replays, the call reaches the local
	// server, whose moved-image route waits for the successor.
	s.switching.Store(true)
	call := `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"oa_messages_send","arguments":{}}}` + "\n"
	go hostLineWriter{s}.Write([]byte(call))
	got, err := bufio.NewReader(fromHost).ReadString('\n')
	if err != nil || got != call || out.Len() != 0 {
		t.Fatal("a call during the switch did not reach the local server", got, err, out.String())
	}
	long := append(bytes.Repeat([]byte("x"), agentStdioLineLimit+10), '\n')
	reader := bufio.NewReaderSize(io.MultiReader(bytes.NewReader(long), strings.NewReader("{\"ok\":1}\n")), 64<<10)
	if line, err := readAgentLine(reader); line != nil || err != nil {
		t.Fatal("an overlong line passed", len(line), err)
	}
	if line, err := readAgentLine(reader); string(line) != "{\"ok\":1}\n" || err != nil {
		t.Fatal(string(line), err)
	}
}

// handoverFixtureMain runs this test binary as a handover fixture:
//
//	OA_HANDOVER_ECHO_FIXTURE=1      copies stdin to stdout, a started successor
//	OA_HANDOVER_OPENCODE_FIXTURE=1  the OpenCode helper composition on stdio
//	                                with main's handover wiring, against an
//	                                in-process chaos runtime; its lifecycle
//	                                record in OA_HANDOVER_STATE
//	OA_HANDOVER_CODEX_FIXTURE=1     the same for the Codex helper composition
func handoverFixtureMain() bool {
	if os.Getenv("OA_HANDOVER_ECHO_FIXTURE") == "1" {
		_, _ = io.Copy(os.Stdout, os.Stdin)
		os.Exit(0)
	}
	application := ""
	switch {
	case os.Getenv("OA_HANDOVER_OPENCODE_FIXTURE") == "1":
		application = "oa-opencode-integration"
	case os.Getenv("OA_HANDOVER_CODEX_FIXTURE") == "1":
		application = "oa-codex-integration"
	default:
		return false
	}
	// As main: the arguments and environment before the OpenCode owner
	// removes its adapter key.
	args, environment := append([]string(nil), os.Args[1:]...), os.Environ()
	program, err := os.Executable()
	if err != nil {
		os.Exit(2)
	}
	ctx := context.Background()
	mode := agentStdioOrdinary
	if slices.Contains(args, "--"+nativecli.RuntimeOwnedOpenCodeFlag) {
		mode = agentStdioRuntimeOwned
	}
	stdio := startAgentStdio(ctx, program, args, environment, testEnrollmentOverride(), mode)
	if err := serveFixtureComposition(withAgentStdio(ctx, stdio), newChatSendRuntime(), application, os.Getpid(), os.Getenv("OA_HANDOVER_STATE"), stdio.transport()); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
	return true
}

// enrolledAt is a runtime that reads the connector enrolled at program.
func enrolledAt(program string) agentEnrollmentRead {
	return enrollmentAnswer(applications.AgentEnrollmentResult{Outcome: applications.OutcomePage, Enrollment: &applications.AgentEnrollment{
		Application: "oa-claude-integration", Program: program, Revision: "kept", State: applications.AgentEnrollmentStateEnrolled}}, nil)
}

func enrollmentAnswer(result applications.AgentEnrollmentResult, err error) agentEnrollmentRead {
	return func(context.Context, string) (applications.AgentEnrollmentResult, error) { return result, err }
}

// testEnrollmentOverride is the fixture's runtime answer: OA_HANDOVER_TEST_ENROLLED
// names the path the runtime keeps the connector at, "published" for the
// path this process started from; unset leaves the real read.
func testEnrollmentOverride() agentEnrollmentRead {
	kept := os.Getenv("OA_HANDOVER_TEST_ENROLLED")
	if kept == "" {
		return nil
	}
	if kept == "published" {
		program, err := os.Executable()
		if err != nil {
			return nil
		}
		kept = program
	}
	return enrolledAt(kept)
}

// A host request written after the successor stopped reading ends with a
// JSON-RPC error response carrying its id, and the line is logged. A host
// notification has no response and is logged.
func TestAgentHandoverStoppedSuccessorAnswersHostRequest(t *testing.T) {
	fromHost, toHelper := io.Pipe()
	fromHelper, toHost := io.Pipe()
	successorIn, toSuccessor := io.Pipe()
	fromSuccessor, successorOut := io.Pipe()
	t.Cleanup(func() { _ = toHelper.Close(); _ = successorOut.Close(); _ = fromHelper.Close() })
	reports := make(chan string, 8)
	report := func(problem string) { reports <- problem }
	stdio := newAgentStdio(fromHost, toHost, report, func(context.Context) (*agentSuccessor, error) {
		return &agentSuccessor{in: toSuccessor, out: fromSuccessor, stop: func() { _ = toSuccessor.Close() }}, nil
	})
	replies := make(chan agentRPC, 8)
	go func() {
		lines := bufio.NewScanner(fromHelper)
		for lines.Scan() {
			var reply agentRPC
			if json.Unmarshal(lines.Bytes(), &reply) == nil {
				replies <- reply
			}
		}
		close(replies)
	}()
	next := func(step string) agentRPC {
		t.Helper()
		select {
		case reply, ok := <-replies:
			if !ok {
				t.Fatalf("%s: the host's stdout closed", step)
			}
			return reply
		case <-time.After(testBound(t)):
			t.Fatalf("%s: no line reached the host", step)
		}
		return agentRPC{}
	}
	write := func(line string) {
		t.Helper()
		if _, err := io.WriteString(toHelper, line+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	// The local server reads the host's first line, which the relay recorded
	// before passing it on.
	local := bufio.NewReader(stdio.localIn)
	if _, err := local.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(io.Discard, local) }()
	if err := stdio.handOver(testCaller(t)); err != nil {
		t.Fatal(err)
	}
	if changed := next("tools changed"); changed.Method != "notifications/tools/list_changed" {
		t.Fatalf("the host read %+v", changed)
	}
	// The successor stops reading.
	_ = successorIn.Close()
	write(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`)
	write(`{"jsonrpc":"2.0","id":"lost-1","method":"tools/call","params":{"name":"oa_models_list","arguments":{}}}`)
	answer := next("the lost request's answer")
	var fault struct {
		Code    int64  `json:"code"`
		Message string `json:"message"`
	}
	if string(answer.ID) != `"lost-1"` || json.Unmarshal(answer.Error, &fault) != nil || fault.Code != -32603 || !strings.HasPrefix(fault.Message, agentSuccessorLost) {
		t.Fatalf("the host read id %s error %s", answer.ID, answer.Error)
	}
	// The relay logs each line it answered, the request after its answer.
	for _, want := range []string{"was not delivered", agentSuccessorLost} {
		select {
		case logged := <-reports:
			if !strings.Contains(logged, want) {
				t.Fatalf("logged %q, want %q", logged, want)
			}
		case <-time.After(testBound(t)):
			t.Fatalf("no log line for %q", want)
		}
	}
}

// codexOtherChatV7 is a second top-level Codex chat.
const codexOtherChatV7 = "01a1fdec-0000-7000-8000-000000000003"

// codexHandoverRecords gives the Codex receiving a home whose session records
// name codexMainThreadV7 and codexOtherChatV7 top-level and
// codexWorkerThreadV7 the main chat's worker.
func codexHandoverRecords(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	writeCodexSessionRecord(t, home, codexMainThreadV7, map[string]any{"source": "vscode", "session_id": codexMainThreadV7})
	writeCodexSessionRecord(t, home, codexOtherChatV7, map[string]any{"source": "vscode", "session_id": codexOtherChatV7})
	writeCodexSessionRecord(t, home, codexWorkerThreadV7, codexWorkerPayload(codexMainThreadV7))
	priorHome, priorTop := codexReceivingHome, codexThreadTopLevel
	codexReceivingHome = func() (string, error) { return home, nil }
	codexThreadTopLevel = codexProvenTopLevel
	t.Cleanup(func() { codexReceivingHome, codexThreadTopLevel = priorHome, priorTop })
}

// bindCodex makes host calls from thread until the helper answers its
// session start observed.
func (h *handoverHost) bindCodex(thread string) {
	h.t.Helper()
	deadline := time.Now().Add(testBound(h.t))
	for {
		out, text := h.callMeta(mcp.Meta{"threadId": thread}, codexSessionStartTool, map[string]any{})
		if !out.IsError && outcomeOf(out) == "observed" {
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatal("the Codex chat was not bound", text)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// successorRow waits for the lifecycle row of the successor from launch n
// that satisfies want.
func (h *handoverHost) successorRow(n int, want func(agentDiagnosticRecord) bool) agentDiagnosticRecord {
	h.t.Helper()
	dir := filepath.Join(h.base, fmt.Sprintf("state-%d", 1+100*n))
	deadline := time.Now().Add(testBound(h.t))
	for {
		rows := readAgentDiagnostics(context.Background(), dir)
		if len(rows) == 1 && want(rows[0]) {
			return rows[0]
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("successor lifecycle rows: %+v", rows)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func receivingThread(row agentDiagnosticRecord) string {
	if row.Receiving == nil {
		return ""
	}
	return row.Receiving.Thread
}

// Owner's PC, 2026-11-28: after the connector update the Codex successor sat
// unbound (missing_thread_metadata) while the old helper had been bound to the
// chat's thread, so an idle chat received no wake until it next called an OA
// tool. The relay replays oa_codex_session_start with the thread the old
// helper bound. A later call from its worker thread, or from another top-level
// chat the old helper refused as foreign, does not change it (security
// review 2026-11-28). The successor binds the bound thread and wakes it with
// no further host call.
func TestAgentHandoverCodexSuccessorBindsTheHostThread(t *testing.T) {
	for name, later := range map[string]string{"worker": codexWorkerThreadV7, "other_chat": codexOtherChatV7} {
		t.Run(name, func(t *testing.T) { codexSuccessorBindsTheBoundThread(t, later) })
	}
}

func codexSuccessorBindsTheBoundThread(t *testing.T, later string) {
	shortenAgentTiming(t)
	codexHandoverRecords(t)
	old, fresh := newChatSendRuntime(), newChatSendRuntime()
	fresh.queue = new(chaosQueue)
	h := startAgentHandoverHost(t, "oa-codex-integration", old, fresh, 1, "2025-06-18")
	h.adopt()
	h.bindCodex(codexMainThreadV7)
	if out, text := h.callMeta(mcp.Meta{"threadId": later}, gateway.ToolMessagesInboxOpen, map[string]any{}); !out.IsError {
		t.Fatal("another thread was served as the chat", text)
	}
	h.moveImage(old)
	if h.stdio.awaitSuccessor(testCaller(t)) != nil || !h.stdio.handedOver() || h.launched() != 1 {
		t.Fatal("the moved Codex helper did not hand over", h.launched())
	}
	h.successorRow(1, func(row agentDiagnosticRecord) bool { return receivingThread(row) == codexMainThreadV7 })
	fresh.deliver()
	woken(t, fresh.queue, 1)
	fresh.queue.mu.Lock()
	woke := fresh.queue.threads[codexMainThreadV7]
	fresh.queue.mu.Unlock()
	if woke != 1 {
		t.Fatal("the wake did not reach the chat's thread", fresh.queue.threads)
	}
	if strings.Contains(h.record.text(), agentHandoverID) {
		t.Fatal("a replayed answer reached the host")
	}
}

// A worker thread never binds a Codex successor (ruling 3, 2026-11-22). The
// relay replays no thread it cannot prove top-level, and the successor applies
// its own proof to a thread the relay offers. The unbound successor still
// serves the host: the main chat binds on its next call.
func TestAgentHandoverCodexWorkerThreadLeavesSuccessorUnbound(t *testing.T) {
	for _, relayProves := range []bool{true, false} {
		t.Run(fmt.Sprintf("relay_proves=%t", relayProves), func(t *testing.T) {
			shortenAgentTiming(t)
			codexHandoverRecords(t)
			old, fresh := newChatSendRuntime(), newChatSendRuntime()
			fresh.queue = new(chaosQueue)
			h := startAgentHandoverHost(t, "oa-codex-integration", old, fresh, 1, "2025-06-18")
			var offered []string
			if !relayProves {
				h.stdio.codexTopLevel = func(thread string) bool {
					offered = append(offered, thread)
					return true
				}
			}
			h.adopt()
			if out, text := h.callMeta(mcp.Meta{"threadId": codexWorkerThreadV7}, gateway.ToolMessagesInboxOpen, map[string]any{}); !out.IsError {
				t.Fatal("a worker thread was served as the chat", text)
			}
			h.moveImage(old)
			if h.stdio.awaitSuccessor(testCaller(t)) != nil || !h.stdio.handedOver() {
				t.Fatal("the moved Codex helper did not hand over")
			}
			if !relayProves && (len(offered) != 1 || offered[0] != codexWorkerThreadV7) {
				t.Fatal("the relay did not offer the worker thread", offered)
			}
			h.successorRow(1, func(row agentDiagnosticRecord) bool { return row.Receiving != nil })
			fresh.deliver()
			time.Sleep(codexHandoverQuietWindow)
			if total, _ := fresh.queue.snapshot(); total != 0 {
				t.Fatal("an unbound successor queued a wake", fresh.queue.threads)
			}
			if row := h.successorRow(1, func(agentDiagnosticRecord) bool { return true }); receivingThread(row) != "" {
				t.Fatal("a worker thread bound the successor", row.Receiving)
			}
			h.bindCodex(codexMainThreadV7)
			h.successorRow(1, func(row agentDiagnosticRecord) bool { return receivingThread(row) == codexMainThreadV7 })
			woken(t, fresh.queue, 1)
		})
	}
}

// The relay keeps the distinct valid threads of host requests, newest last
// and bounded, and replays the newest one proven top-level.
func TestAgentStdioKeepsNewestHostThreads(t *testing.T) {
	s := &agentStdio{starts: map[string]json.RawMessage{}, sends: map[string]string{}, uncertain: map[string]bool{}}
	call := func(id int, thread any) {
		s.recordHost(rpcLine(id, "tools/call", map[string]any{"name": gateway.ToolModels, "arguments": map[string]any{}, "_meta": map[string]any{"threadId": thread}}))
	}
	call(1, codexMainThreadV7)
	call(2, codexWorkerThreadV7)
	call(3, 5)
	call(4, "not-a-thread")
	s.recordHost(rpcLine(5, "tools/call", map[string]any{"name": gateway.ToolModels, "arguments": map[string]any{"threadId": codexMainThreadV7}}))
	if fmt.Sprint(s.threads) != fmt.Sprint([]string{codexMainThreadV7, codexWorkerThreadV7}) {
		t.Fatal("host threads", s.threads)
	}
	s.codexTopLevel = func(thread string) bool { return thread == codexMainThreadV7 }
	if got := s.codexHandoverThread("", s.threads); got != codexMainThreadV7 {
		t.Fatal("the newest top-level thread was not chosen", got)
	}
	s.codexTopLevel = func(string) bool { return false }
	if got := s.codexHandoverThread("", s.threads); got != "" {
		t.Fatal("an unproven thread was chosen", got)
	}
	if got := s.codexHandoverThread(codexOtherChatV7, s.threads); got != codexOtherChatV7 {
		t.Fatal("the bound thread was not chosen", got)
	}
	call(6, codexMainThreadV7)
	if s.threads[len(s.threads)-1] != codexMainThreadV7 || len(s.threads) != 2 {
		t.Fatal("a repeated thread did not become the newest", s.threads)
	}
	for n := range 2 * agentHandoverThreads {
		call(10+n, fmt.Sprintf("%08x-0000-4000-8000-%012x", n, n))
	}
	if newest := fmt.Sprintf("%08x-0000-4000-8000-%012x", 2*agentHandoverThreads-1, 2*agentHandoverThreads-1); len(s.threads) != agentHandoverThreads || s.threads[len(s.threads)-1] != newest {
		t.Fatal("host threads are not bounded newest last", s.threads)
	}
}

// codexHandoverQuietWindow is how long a test watches for a wake that must
// not come. Under shortenAgentTiming a bound receiver queues a delivered
// wake within one 150 ms renewal plus the 50 ms wake cooldown; 300 ms leaves
// one more renewal of margin.
const codexHandoverQuietWindow = 300 * time.Millisecond

// handoverBindObservation is the caller deadline for a binding a forbidding
// runtime never observes. The successor answers each start within the
// shortened admission wait (300 ms); three seconds covers several doubling
// repeats under parallel load.
const handoverBindObservation = 3 * time.Second

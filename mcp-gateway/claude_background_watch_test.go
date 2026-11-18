package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	asks "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	waitwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/responderwait"
	facade "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

type claudeParkedHeadersFixture struct {
	started chan error
	closed  chan struct{}
}

func (*claudeParkedHeadersFixture) claudeParkedBinding() error { return nil }

func (*claudeParkedHeadersFixture) wait(ctx context.Context, _, revision string, waitMs int64) (wire.Page, error) {
	if _, ok := ctx.Deadline(); !ok || revision != "" || waitMs != 0 {
		return wire.Page{}, fmt.Errorf("seed needs the bounded initial Headers observation")
	}
	return wire.Page{Outcome: wire.OutcomePage, Revision: "r1"}, nil
}

func (s *claudeParkedHeadersFixture) waitHeaders(ctx context.Context, _ string, page wire.Page, fallback int64) (wire.Page, bool, error) {
	if _, ok := ctx.Deadline(); ok || page.Revision != "r1" || fallback != 0 {
		s.started <- fmt.Errorf("the parked watch inherited an ordinary deadline or wrong seed")
	} else {
		s.started <- nil
	}
	<-ctx.Done()
	return wire.Page{}, true, ctx.Err()
}

func (s *claudeParkedHeadersFixture) Close() error {
	close(s.closed)
	return nil
}

func TestClaudeBackgroundWatchFencesAdapterOccurrenceAndJoinsOnEnd(t *testing.T) {
	checkClaudeBackgroundRetirement(t, false)
}

func TestClaudeBackgroundHandoverJoinsOldWatchWithNoAsksGrant(t *testing.T) {
	checkClaudeBackgroundRetirement(t, true)
}

func checkClaudeBackgroundRetirement(t *testing.T, handover bool) {
	t.Helper()
	shortenAgentTiming(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "opaque-vendor-chat")
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	// The real lifecycle binds its wake ledger in the helper's private state.
	_, diagnosticContext, _ := diagnosticFixture(t)
	ctx, cancel := context.WithCancel(diagnosticContext)
	defer cancel()
	runtime := newChaosRuntime()
	presence, err := runtime.Announce(ctx, facade.ApplicationPresence{Application: "oa-claude-integration", LeaseMs: codexHeadersTestAdmission.Milliseconds(), Contexts: []facade.ApplicationContext{{Name: "source"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.InboxOpenChat(presence.Instance, "source", "", wire.ChatBinding{}); err != nil {
		t.Fatal(err)
	}
	fixture := &claudeParkedHeadersFixture{started: make(chan error, 1), closed: make(chan struct{})}
	gate := new(agentToolAdmission)
	gate.confirm(time.Now().Add(codexHeadersTestAdmission))
	b := &messagesBackend{application: "oa-claude-integration", instance: presence.Instance, contextName: "source", status: &messagesInboxStatus{admission: gate, chatSource: true},
		native: func(context.Context) (nativeMessages, error) { return runtime, nil }, codexHeaders: func(_, _ context.Context) (codexHeadersSession, error) {
			return fixture, nil
		}}
	if handover {
		// A held launcher alone grants no Asks observer and must still park
		// independently on Messages.
		b.asksAnswering = true
		b.asksAccess = func(context.Context) (string, error) { return "not_granted", nil }
		b.responder = func(context.Context) (gateway.AsksResponder, error) {
			return nil, fmt.Errorf("this launcher has no grant")
		}
		b.openResponderObserve = func(context.Context, context.Context) (*openCodeAsksObserver, error) {
			return nil, fmt.Errorf("a launcher without a grant must not observe Asks")
		}
	}
	configureInertChatPresence(b, runtime)
	ready := make(chan struct{})
	var announceReady sync.Once
	presenceAttempt := b.chatPresence
	b.chatPresence = func(call context.Context, name string, status *messagesInboxStatus, confirm func(string), readmit bool) error {
		return presenceAttempt(call, name, status, func(instance string) {
			confirm(instance)
			announceReady.Do(func() { close(ready) })
		}, readmit)
	}
	fromHost, toHelper := io.Pipe()
	fromHelper, toHost := io.Pipe()
	var launch func(context.Context) (*agentSuccessor, error)
	if handover {
		fresh, folder := newChatSendRuntime(), t.TempDir()
		launch = func(context.Context) (*agentSuccessor, error) {
			localIn, successorIn := io.Pipe()
			successorOut, localOut := io.Pipe()
			run, stop := context.WithCancel(ctx)
			served := serveHandoverComposition(t, folder, b.application, run, fresh, 1, guardedStdio(localIn, localOut, nil), func() { _ = localOut.Close() })
			t.Cleanup(func() {
				stop()
				_ = successorIn.Close()
				select {
				case <-served:
				case <-time.After(testBound(t)):
					t.Error("successor did not join")
				}
			})
			return &agentSuccessor{in: successorIn, out: successorOut, stop: stop}, nil
		}
	}
	stdio := newAgentStdio(fromHost, toHost, nil, launch)
	server := gateway.NewServer(b)
	done := make(chan error, 1)
	go func() {
		done <- runClaudeChatServer(context.WithValue(ctx, claudeBackgroundHelperKey{}, stdio), server, b, stdio.transport())
		_ = toHost.Close()
	}()
	defer func() {
		cancel()
		_ = fromHost.Close()
		_ = toHelper.Close()
		_ = fromHelper.Close()
		_ = toHost.Close()
		select {
		case <-done:
		case <-time.After(testBound(t)):
			t.Error("Claude MCP server did not join")
		}
	}()
	short, finish := context.WithTimeout(ctx, testBound(t))
	defer finish()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test Claude host", Version: "1"}, nil).Connect(short, &mcp.IOTransport{Reader: fromHelper, Writer: toHelper}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	invoke := func(name string, args any) map[string]any {
		t.Helper()
		out, err := client.CallTool(short, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || len(out.Content) != 1 {
			t.Fatalf("%s: %v %v", name, out, err)
		}
		var value map[string]any
		if err := json.Unmarshal([]byte(out.Content[0].(*mcp.TextContent).Text), &value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	key := strings.Repeat("ab", 16)
	start := invoke(claudeSessionStartTool, map[string]any{"adapter_key": key})
	if start["outcome"] != "observed" || start["background_watch"] != "supported" {
		t.Fatal(start)
	}
	select {
	case <-ready:
	case <-short.Done():
		t.Fatal("receiver did not admit its occurrence")
	}
	input := claudeBackgroundWatchInput{AdapterKey: key, ChildInstance: start["child_instance"].(string), SessionID: "opaque-vendor-chat", Revision: "r1"}
	wrong := input
	wrong.AdapterKey = strings.Repeat("cd", 16)
	if refused := invoke(gateway.ToolClaudeBackgroundWatch, wrong); refused["outcome"] != "unavailable" {
		t.Fatal(refused)
	}
	watchDone := make(chan error, 1)
	go func() {
		out, err := client.CallTool(short, &mcp.CallToolParams{Name: gateway.ToolClaudeBackgroundWatch, Arguments: input})
		if err == nil {
			var value map[string]any
			err = json.Unmarshal([]byte(out.Content[0].(*mcp.TextContent).Text), &value)
			if err == nil && value["outcome"] != "unavailable" {
				err = fmt.Errorf("retired watch returned a live page: %v", value)
			}
		}
		watchDone <- err
	}()
	select {
	case err := <-fixture.started:
		if err != nil {
			t.Fatal(err)
		}
	case <-short.Done():
		t.Fatal("authorized watch did not park", short.Err())
	}
	if foreground := invoke(gateway.ToolMessagesWatch, map[string]any{"wait_ms": 0}); foreground["outcome"] != "page" {
		t.Fatal("park blocked the ordinary read", foreground)
	}
	if busy := invoke(gateway.ToolClaudeBackgroundWatch, input); busy["outcome"] != "unavailable" {
		t.Fatal("second call occupied the same occurrence", busy)
	}
	if handover {
		if err := stdio.handOver(short); err != nil {
			t.Fatal(err)
		}
		select {
		case <-fixture.closed:
		default:
			t.Fatal("transfer returned before joining the parked native call")
		}
	} else {
		end := invoke(claudeSessionEndTool, map[string]any{"child_instance": input.ChildInstance, "session_id": input.SessionID, "adapter_key": key})
		if end["outcome"] != "ended" {
			t.Fatal(end)
		}
	}
	select {
	case err := <-watchDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-short.Done():
		t.Fatal("parked call did not join", short.Err())
	}
	select {
	case <-fixture.closed:
	default:
		t.Fatal("private session remained open past retirement")
	}
	if handover {
		stdio.outMu.Lock()
		pending := stdio.claudeBackground != nil
		stdio.outMu.Unlock()
		if pending {
			t.Fatal("old completion did not release its route capacity")
		}
		newStart := invoke(claudeSessionStartTool, map[string]any{"adapter_key": key})
		if newStart["outcome"] != "observed" || newStart["child_instance"] == input.ChildInstance {
			t.Fatal("successor did not observe a fresh occurrence on the same connection", newStart)
		}
	} else if stale := invoke(gateway.ToolClaudeBackgroundWatch, input); stale["outcome"] != "unavailable" {
		t.Fatal("retired occurrence reentered", stale)
	}
}

func TestClaudeBackgroundWriterRefusesAReadyPageAfterRouteTransfer(t *testing.T) {
	var out bytes.Buffer
	s := &agentStdio{hostOut: &out, imageMoved: func() bool { return false }, claudeBackgroundEnabled: true}
	const id = `"old-held-call"`
	call, err := json.Marshal(agentCallParams{Name: gateway.ToolClaudeBackgroundWatch})
	if err != nil || !s.queueClaudeBackground(agentRPC{ID: json.RawMessage(id), Method: "tools/call", Params: call}) {
		t.Fatal("old request did not enter the route", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	if !s.bindClaudeBackground(func() bool { return true }, cancel, done) {
		t.Fatal("old request did not acquire its observation")
	}
	page, err := claudeBackgroundReply(gateway.MessagesWatchResult{Page: wire.Page{Outcome: wire.OutcomePage, Revision: "r1"}})
	if err != nil {
		t.Fatal(err)
	}
	line, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id), "result": page})
	if err != nil {
		t.Fatal(err)
	}
	s.outMu.Lock()
	joined := s.retireLocalHeadersLocked()
	s.outMu.Unlock()
	if joined != done || ctx.Err() != context.Canceled {
		t.Fatal("route transfer did not cancel its original observation")
	}
	close(done)
	if err := s.writeLocal(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	var response agentRPC
	if err := json.Unmarshal(out.Bytes(), &response); err != nil || string(response.ID) != id {
		t.Fatal("old host request got no correlated terminal reply", err)
	}
	if outcome, _ := agentResultOutcome(response.Result); outcome != "unavailable" || s.claudeBackground != nil {
		t.Fatal("ready page escaped old route retirement or did not release its slot", outcome)
	}
}

func TestClaudeBackgroundDuplicateIDLeavesOriginalObservationInFlight(t *testing.T) {
	var out bytes.Buffer
	s := &agentStdio{hostOut: &out, imageMoved: func() bool { return false }, claudeBackgroundEnabled: true}
	params, err := json.Marshal(agentCallParams{Name: gateway.ToolClaudeBackgroundWatch})
	if err != nil {
		t.Fatal(err)
	}
	const id = `"original-observation"`
	request := agentRPC{ID: json.RawMessage(id), Method: "tools/call", Params: params}
	if !s.queueClaudeBackground(request) {
		t.Fatal("original request did not enter the route")
	}
	original := s.claudeBackground
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	if !s.bindClaudeBackground(func() bool { return true }, cancel, done) {
		t.Fatal("request did not acquire its observation")
	}
	if s.queueClaudeBackground(request) || s.claudeBackground != original || ctx.Err() != nil || out.Len() != 0 {
		t.Fatal("duplicate ID changed or answered the live observation")
	}
	close(done)
	if err := s.writeLocal(claudeBackgroundUnavailableLine(request.ID)); err != nil {
		t.Fatal(err)
	}
	var response agentRPC
	if err := json.Unmarshal(out.Bytes(), &response); err != nil || string(response.ID) != id || s.claudeBackground != nil {
		t.Fatal("the original terminal result did not release its own route slot", err)
	}
}

type claudeAsksSignal struct {
	ctx     context.Context
	change  <-chan struct{}
	advance func()
}

func (s claudeAsksSignal) Observe(cursor string, waitMs int64) (waitwire.WaitingChange, error) {
	switch {
	case cursor == "" && waitMs == 0:
		return waitwire.WaitingChange{Outcome: waitwire.OutcomePage, Next: "r1"}, nil
	case cursor == "r1" && waitMs == openCodeAsksObserveMaxMs:
		select {
		case <-s.change:
			s.advance()
			return waitwire.WaitingChange{Outcome: waitwire.OutcomePage, Next: "r2"}, nil
		case <-s.ctx.Done():
			return waitwire.WaitingChange{}, s.ctx.Err()
		}
	case cursor == "r2" && waitMs == openCodeAsksObserveMaxMs:
		<-s.ctx.Done()
		return waitwire.WaitingChange{}, s.ctx.Err()
	default:
		return waitwire.WaitingChange{}, fmt.Errorf("unexpected Observe cursor/budget %q/%d", cursor, waitMs)
	}
}

func (claudeAsksSignal) ListWaiting(string, int64) (waitwire.WaitingPage, error) {
	return waitwire.WaitingPage{Outcome: waitwire.OutcomePage, Complete: true}, nil
}

type claudeAsksFixtureSession struct {
	*fixtureResponderObserveSession
}

func (claudeAsksFixtureSession) claudeParkedBinding() error { return nil }

func TestClaudeBackgroundAsksObserveWakesWithoutAHeadersChange(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	status := func(name string) *messagesInboxStatus {
		gate := new(agentToolAdmission)
		gate.confirm(time.Now().Add(codexHeadersTestAdmission))
		s := &messagesInboxStatus{admission: gate}
		s.setInstance(name)
		return s
	}
	const privateChoice = "disposable-choice-id"
	responder := &asksWakeResponder{}
	headers := &claudeParkedHeadersFixture{started: make(chan error, 1), closed: make(chan struct{})}
	change := make(chan struct{})
	receiver := &messagesBackend{contextName: "exact-chat", status: status("chat")}
	b := &messagesBackend{status: status("source"), chatReceiver: receiver, asksAnswering: true,
		asksAccess: func(context.Context) (string, error) { return "permitted", nil },
		responder:  func(context.Context) (gateway.AsksResponder, error) { return responder, nil },
		codexHeaders: func(_, _ context.Context) (codexHeadersSession, error) {
			return headers, nil
		},
		openResponderObserve: func(setup, lifetime context.Context) (*openCodeAsksObserver, error) {
			owner, stop := context.WithCancel(lifetime)
			session := claudeAsksFixtureSession{&fixtureResponderObserveSession{negotiated: true,
				ResponderWaitDispatcher: &waitwire.ResponderWaitDispatcher{HandlerFor: func(request context.Context) waitwire.ResponderWait {
					return claudeAsksSignal{request, change, func() {
						responder.choices = []asks.AnswerableChoice{{ID: privateChoice}}
					}}
				}}}}
			o := &openCodeAsksObserver{session: session, owner: owner, stop: stop}
			var err error
			o.cursor, err = o.seed(setup)
			if err != nil {
				stop()
			}
			return o, err
		}}
	result := make(chan gateway.MessagesWatchResult, 1)
	go func() {
		result <- b.observeClaudeBackground(ctx, receiver, claudeBackgroundWatchInput{Revision: "r1"})
	}()
	needs, finish := context.WithTimeout(t.Context(), testBound(t))
	defer finish()
	select {
	case err := <-headers.started:
		if err != nil {
			t.Fatal(err)
		}
	case <-needs.Done():
		t.Fatal("Messages did not park alongside delegated Asks")
	}
	close(change)
	select {
	case out := <-result:
		encoded, err := json.Marshal(out)
		if err != nil || out.Outcome != wire.OutcomePage || out.Revision != "r1" || out.AsksWake == "" ||
			out.AnswerableAsks == nil || *out.AnswerableAsks != 1 || strings.Contains(string(encoded), privateChoice) {
			t.Fatal("delegated change did not provide an eligible content-free wake", out, err)
		}
	case <-needs.Done():
		t.Fatal("Asks change did not finish the held call")
	}
	select {
	case <-headers.closed:
	default:
		t.Fatal("losing Messages wait was left attached")
	}
}

package agentconn

import (
	"bufio"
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
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/handover"
)

type claudeParkedHeadersFixture struct {
	started chan error
	closed  chan struct{}
}

func (*claudeParkedHeadersFixture) parkedBinding() error { return nil }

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

func checkClaudeBackgroundRetirement(t *testing.T, transfer bool) {
	t.Helper()
	shortenAgentTiming(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "opaque-vendor-chat")
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	// The real lifecycle binds its wake ledger in the helper's private state.
	_, diagnosticContext, _ := mainDiagnosticFixture(t)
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
	gate := newAgentToolAdmission()
	gate.Confirm(time.Now().Add(codexHeadersTestAdmission))
	b := &messagesBackend{application: "oa-claude-integration", instance: presence.Instance, contextName: "source", status: &messagesInboxStatus{admission: gate, chatSource: true},
		native: func(context.Context) (nativeMessages, error) { return runtime, nil }, headerSessions: func(_, _ context.Context) (headersSession, error) {
			return fixture, nil
		}}
	if transfer {
		// A held launcher alone grants no Asks observer and must still park
		// independently on Messages.
		b.asksAnswering = true
		b.asksAccess = func(context.Context) (string, error) { return "not_granted", nil }
		b.responder = func(context.Context) (gateway.AsksResponder, error) {
			return nil, fmt.Errorf("this launcher has no grant")
		}
		b.openResponderObserve = func(context.Context, context.Context) (*asksObserver, error) {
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
	var launch func(context.Context) (*handover.Successor, error)
	if transfer {
		fresh, folder := newChatSendRuntime(), t.TempDir()
		launch = func(context.Context) (*handover.Successor, error) {
			localIn, successorIn := io.Pipe()
			successorOut, localOut := io.Pipe()
			run, stop := context.WithCancel(ctx)
			served := serveHandoverComposition(t, folder, b.application, run, fresh, 1, handover.Guarded(localIn, localOut, nil), func() { _ = localOut.Close() })
			t.Cleanup(func() {
				stop()
				_ = successorIn.Close()
				select {
				case <-served:
				case <-time.After(testBound(t)):
					t.Error("successor did not join")
				}
			})
			return &handover.Successor{In: successorIn, Out: successorOut, Stop: stop}, nil
		}
	}
	stdio := newAgentStdio(fromHost, toHost, nil, launch, nil)
	server := gateway.NewServer(b)
	done := make(chan error, 1)
	go func() {
		done <- runClaudeChatServer(context.WithValue(ctx, claudeBackgroundHelperKey{}, stdio), server, b, stdio.Transport())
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
	if refused := invoke(modBackgroundWatchTool, wrong); refused["outcome"] != "unavailable" {
		t.Fatal(refused)
	}
	watchDone := make(chan error, 1)
	go func() {
		out, err := client.CallTool(short, &mcp.CallToolParams{Name: modBackgroundWatchTool, Arguments: input})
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
	if busy := invoke(modBackgroundWatchTool, input); busy["outcome"] != "unavailable" {
		t.Fatal("second call occupied the same occurrence", busy)
	}
	if transfer {
		if err := stdio.HandOver(short); err != nil {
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
	if transfer {
		stdio.LockOutput()
		pending := stdio.claudeBackground != nil
		stdio.UnlockOutput()
		if pending {
			t.Fatal("old completion did not release its route capacity")
		}
		newStart := invoke(claudeSessionStartTool, map[string]any{"adapter_key": key})
		if newStart["outcome"] != "observed" || newStart["child_instance"] == input.ChildInstance {
			t.Fatal("successor did not observe a fresh occurrence on the same connection", newStart)
		}
	} else if stale := invoke(modBackgroundWatchTool, input); stale["outcome"] != "unavailable" {
		t.Fatal("retired occurrence reentered", stale)
	}
}

// answeredPing is a mute child's stdin: it answers the hand-over's ping once
// on answer and passes every other line on.
type answeredPing struct {
	io.WriteCloser
	answer *io.PipeWriter
}

func (p answeredPing) Write(line []byte) (int, error) {
	var message handover.RPC
	if json.Unmarshal(line, &message) != nil || message.Method != "ping" {
		return p.WriteCloser.Write(line)
	}
	go func() {
		_, _ = fmt.Fprintf(p.answer, "{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{}}\n", message.ID)
		_ = p.answer.Close()
	}()
	return len(line), nil
}

func TestClaudeBackgroundWriterRefusesAReadyPageAfterRouteTransfer(t *testing.T) {
	ctx := testCaller(t)
	fromHost, toRelay := io.Pipe()
	successorOut, successorWriter := io.Pipe()
	t.Cleanup(func() { _ = toRelay.Close(); _ = successorWriter.Close() })
	pong, answer := io.Pipe()
	out := new(lockedBuffer)
	s := newAgentStdio(fromHost, out, nil, func(context.Context) (*handover.Successor, error) {
		// The silent successor answers the hand-over's ping alone.
		return &handover.Successor{In: answeredPing{WriteCloser: stdoutCloser{io.Discard}, answer: answer}, Out: struct {
			io.Reader
			io.Closer
		}{io.MultiReader(pong, successorOut), successorOut}}, nil
	}, func() bool { return false })
	s.LockOutput()
	s.claudeBackgroundEnabled = true
	s.UnlockOutput()
	local := bufio.NewReader(s.Transport().Reader)
	go func() { _, _ = io.WriteString(toRelay, `{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n") }()
	if _, err := local.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	const id = `"old-held-call"`
	call, err := json.Marshal(map[string]string{"name": modBackgroundWatchTool})
	if err != nil || !s.queueClaudeBackground(handover.RPC{ID: json.RawMessage(id), Method: "tools/call", Params: call}) {
		t.Fatal("old request did not enter the route", err)
	}
	observation, cancel := context.WithCancel(ctx)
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
	transferred := make(chan error, 1)
	go func() { transferred <- s.HandOver(ctx) }()
	select {
	case <-observation.Done():
	case <-ctx.Done():
		t.Fatal("route transfer did not cancel its original observation")
	}
	select {
	case err := <-transferred:
		t.Fatal("the transfer returned before joining its observation", err)
	default:
	}
	close(done)
	if err := <-transferred; err != nil {
		t.Fatal(err)
	}
	if _, err := s.Transport().Writer.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	var response handover.RPC
	for _, raw := range bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n")) {
		var message handover.RPC
		if json.Unmarshal(raw, &message) == nil && string(message.ID) == id {
			response = message
		}
	}
	var result struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	s.LockOutput()
	released := s.claudeBackground == nil
	s.UnlockOutput()
	if json.Unmarshal(response.Result, &result) != nil || len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, `"outcome":"unavailable"`) || !released {
		t.Fatal("ready page escaped old route retirement or did not release its slot", string(response.Result))
	}
}

// lockedBuffer is a host's stdout the relay and the test share.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buf.Bytes()...)
}

func TestClaudeBackgroundDuplicateIDLeavesOriginalObservationInFlight(t *testing.T) {
	out := new(lockedBuffer)
	s := newAgentStdio(eofReader{}, out, nil, nil, func() bool { return false })
	s.LockOutput()
	s.claudeBackgroundEnabled = true
	s.UnlockOutput()
	params, err := json.Marshal(map[string]string{"name": modBackgroundWatchTool})
	if err != nil {
		t.Fatal(err)
	}
	const id = `"original-observation"`
	request := handover.RPC{ID: json.RawMessage(id), Method: "tools/call", Params: params}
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
	if s.queueClaudeBackground(request) || s.claudeBackground != original || ctx.Err() != nil || len(out.Bytes()) != 0 {
		t.Fatal("duplicate ID changed or answered the live observation")
	}
	close(done)
	if _, err := s.Transport().Writer.Write(claudeBackgroundUnavailableLine(request.ID)); err != nil {
		t.Fatal(err)
	}
	var response handover.RPC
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
	case cursor == "r1" && waitMs == asksObserveMaxMs:
		select {
		case <-s.change:
			s.advance()
			return waitwire.WaitingChange{Outcome: waitwire.OutcomePage, Next: "r2"}, nil
		case <-s.ctx.Done():
			return waitwire.WaitingChange{}, s.ctx.Err()
		}
	case cursor == "r2" && waitMs == asksObserveMaxMs:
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

func (claudeAsksFixtureSession) parkedBinding() error { return nil }

func TestClaudeBackgroundAsksObserveWakesWithoutAHeadersChange(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	status := func(name string) *messagesInboxStatus {
		gate := newAgentToolAdmission()
		gate.Confirm(time.Now().Add(codexHeadersTestAdmission))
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
		headerSessions: func(_, _ context.Context) (headersSession, error) {
			return headers, nil
		},
		openResponderObserve: func(setup, lifetime context.Context) (*asksObserver, error) {
			owner, stop := context.WithCancel(lifetime)
			session := claudeAsksFixtureSession{&fixtureResponderObserveSession{negotiated: true,
				ResponderWaitDispatcher: &waitwire.ResponderWaitDispatcher{HandlerFor: func(request context.Context) waitwire.ResponderWait {
					return claudeAsksSignal{request, change, func() {
						responder.choices = []asks.AnswerableChoice{{ID: privateChoice}}
					}}
				}}}}
			o := &asksObserver{session: session, owner: owner, stop: stop}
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

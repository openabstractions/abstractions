package agentconn

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	facade "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// startHost names chat-1 at start once release closes, and reads calls as
// metaHost does.
type startHost struct {
	metaHost
	release chan struct{}
	ended   chan error
}

func (h startHost) ChatAtStart(ctx context.Context) (wire.ChatBinding, error) {
	select {
	case <-h.release:
	case <-ctx.Done():
		h.ended <- ctx.Err()
		<-h.release
	}
	return wire.ChatBinding{ChatID: "chat-1", ChatTitle: "Named at start"}, nil
}

// serveStartHost serves host over a chaos runtime and returns the runtime,
// a connected client and a stop function.
func serveStartHost(t *testing.T, host HostChat) (*chaosRuntime, chan wire.ChatBinding, *mcp.ClientSession, context.Context, func()) {
	t.Helper()
	return serveStartHostAs(t, host, "example-integration")
}

// serveStartHostAs is serveStartHost for the app named application.
func serveStartHostAs(t *testing.T, host HostChat, application string) (*chaosRuntime, chan wire.ChatBinding, *mcp.ClientSession, context.Context, func()) {
	t.Helper()
	return serveStartHostOn(t, host, application, nil)
}

// serveStartHostOn is serveStartHostAs whose server first gets the tools
// prepare adds, when prepare is set.
// provenTurnHost serves application as a host that states how each turn
// starts, as a host piece that may latch its key from a call.
func provenTurnHost(t *testing.T, application string) {
	t.Helper()
	previous := hosted.Load()
	hosted.Store(&hostedAgent{application: application, agent: agentValue{personTurn: true, statesTurnStart: true}})
	t.Cleanup(func() { hosted.Store(previous) })
}

func serveStartHostOn(t *testing.T, host HostChat, application string, prepare func(*mcp.Server)) (*chaosRuntime, chan wire.ChatBinding, *mcp.ClientSession, context.Context, func()) {
	t.Helper()
	shortenAgentTiming(t)
	runtime := newChaosRuntime()
	bindings := make(chan wire.ChatBinding, 16)
	runtime.onChatBinding = func(b wire.ChatBinding) {
		select {
		case bindings <- b:
		default:
		}
	}
	const source = "source-1"
	_, diagnosticContext, _ := mainDiagnosticFixture(t)
	ctx, cancel := context.WithCancel(diagnosticContext)
	if deadline, ok := t.Deadline(); ok {
		// Every call and wait of the test ends with the test's own limit.
		ctx, cancel = context.WithDeadline(diagnosticContext, deadline)
	}
	presence, err := runtime.Announce(ctx, facade.ApplicationPresence{Application: application, LeaseMs: 60000, Contexts: []facade.ApplicationContext{{Name: source}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.InboxOpenChat(presence.Instance, source, "", wire.ChatBinding{}); err != nil {
		t.Fatal(err)
	}
	bound, err := bindMessagesBackend(new(chaosBackend), application, presence.Instance, source, func(context.Context) (nativeMessages, error) { return chatTitleView{runtime}, nil })
	if err != nil {
		t.Fatal(err)
	}
	b := bound.(*messagesBackend)
	configureInertChatPresence(b, runtime)
	st, ct := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() {
		server := gateway.NewServer(b)
		if prepare != nil {
			prepare(server)
		}
		done <- hostChatServe(host)(ctx, server, b, agentServe{transport: st})
	}()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "host", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	return runtime, bindings, session, ctx, func() { session.Close(); cancel(); <-done }
}

// chatOpened reports whether the runtime holds a binding of chat with title.
func chatOpened(runtime *chaosRuntime, chat, title string) bool {
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	for _, claim := range runtime.chatBindings {
		if claim.ChatID == chat && claim.ChatTitle == title {
			return true
		}
	}
	return false
}

// TestChatAtStartBindsBeforeAnyCall: the chat a Host names at start opens
// its inbox before any tool call, and a later call's ChatOf of the same chat
// changes nothing.
func TestChatAtStartBindsBeforeAnyCall(t *testing.T) {
	host := startHost{release: make(chan struct{}), ended: make(chan error, 1)}
	close(host.release)
	_, bindings, session, ctx, stop := serveStartHost(t, host)
	defer stop()
	for opened := false; !opened; {
		select {
		case b := <-bindings:
			opened = b.ChatID == "chat-1" && b.ChatTitle == "Named at start"
		case <-ctx.Done():
			t.Fatal("the chat named at start opened no inbox")
		}
	}
	params := &mcp.CallToolParams{Name: ToolChatStart, Arguments: map[string]any{}}
	params.SetMeta(map[string]any{"example/chat": "chat-1", "example/title": "Named at start"})
	out, err := session.CallTool(ctx, params)
	if err != nil {
		t.Fatal(err)
	}
	if text := out.Content[0].(*mcp.TextContent).Text; out.IsError || !strings.Contains(text, `"observed"`) {
		t.Fatalf("a call in the chat named at start: %s", text)
	}
}

// TestChatOfFirstEndsChatAtStart: a call binds first; the Host's ChatAtStart
// ends, and its late result binds nothing.
func TestChatOfFirstEndsChatAtStart(t *testing.T) {
	host := startHost{release: make(chan struct{}), ended: make(chan error, 1)}
	runtime, _, session, ctx, stop := serveStartHost(t, host)
	defer stop()
	params := &mcp.CallToolParams{Name: ToolChatStart, Arguments: map[string]any{}}
	params.SetMeta(map[string]any{"example/chat": "chat-2", "example/title": "Bound by a call"})
	for last := ""; ; {
		out, err := session.CallTool(ctx, params)
		if err != nil {
			t.Fatalf("a call's start: %v; its last answer: %s", err, last)
		}
		last = out.Content[0].(*mcp.TextContent).Text
		if !out.IsError && strings.Contains(last, `"observed"`) {
			break
		}
		if !strings.Contains(last, "unavailable") || ctx.Err() != nil {
			t.Fatalf("a call's start: %s", last)
		}
	}
	select {
	case <-host.ended:
	case <-ctx.Done():
		t.Fatal("ChatAtStart went on after a call bound the chat")
	}
	close(host.release)
	if out, err := session.CallTool(ctx, params); err != nil || out.IsError {
		t.Fatalf("the call's chat after the late start result: %v", err)
	}
	if chatOpened(runtime, "chat-1", "Named at start") {
		t.Fatal("the late start result opened its chat")
	}
}

// TestCallsWithoutAChatServeTheChatNamedAtStart: a Host whose calls name no
// chat serves the chat it named at start. A call that comes before the
// start is read waits for it, and a call that names another chat is refused.
func TestCallsWithoutAChatServeTheChatNamedAtStart(t *testing.T) {
	host := startHost{release: make(chan struct{}), ended: make(chan error, 1)}
	_, bindings, session, ctx, stop := serveStartHost(t, host)
	defer stop()
	call := func(name string, meta map[string]any) (string, error) {
		params := &mcp.CallToolParams{Name: name, Arguments: map[string]any{}}
		if meta != nil {
			params.SetMeta(meta)
		}
		out, err := session.CallTool(ctx, params)
		if err != nil {
			return "", err
		}
		return out.Content[0].(*mcp.TextContent).Text, nil
	}
	type answer struct {
		text string
		err  error
	}
	first := make(chan answer, 1)
	go func() { text, err := call(ToolChatStart, nil); first <- answer{text, err} }()
	close(host.release)
	start := <-first
	if start.err != nil {
		t.Fatalf("a start before the chat named at start was read: %v", start.err)
	}
	if !strings.Contains(start.text, `"observed"`) {
		// The start came before the chat's receiver opened. The receiver
		// opens beside it; once the runtime holds the chat's inbox, the
		// next start observes the chat.
		if !strings.Contains(start.text, `"unavailable"`) {
			t.Fatalf("a start in the chat named at start: %s", start.text)
		}
		for opened := false; !opened; {
			select {
			case b := <-bindings:
				opened = b.ChatID == "chat-1"
			case <-ctx.Done():
				t.Fatalf("the chat named at start opened no inbox; the start's answer: %s", start.text)
			}
		}
		text, err := call(ToolChatStart, nil)
		if err != nil || !strings.Contains(text, `"observed"`) {
			t.Fatalf("a start after the chat's inbox opened: %v %s", err, text)
		}
	}
	mustCall := func(name string, meta map[string]any) string {
		text, err := call(name, meta)
		if err != nil {
			t.Fatal(name, err)
		}
		return text
	}
	if text := mustCall(gateway.ToolMessagesRead, nil); strings.Contains(text, "names no chat") {
		t.Fatalf("a messages call in the chat named at start: %s", text)
	}
	if text := mustCall(ToolChatStart, map[string]any{"example/chat": "chat-2"}); strings.Contains(text, `"observed"`) {
		t.Fatalf("a call naming another chat: %s", text)
	}
}

func (startHost) ChatLifecycle() bool { return true }

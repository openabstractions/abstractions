package agentconn

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	facade "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// recordHost is metaHost whose program records each chat's title and the
// chat it continues.
type recordHost struct{ metaHost }

func (recordHost) ChatRecord(_ context.Context, id string) (string, string, error) {
	return "Recorded " + id, "chat-0", nil
}

// renamedHost is metaHost whose program's recorded title changes.
type renamedHost struct {
	metaHost
	title *atomic.Value
}

func (h renamedHost) ChatRecord(context.Context, string) (string, string, error) {
	return h.title.Load().(string), "", nil
}

// TestChatOpensWithTheHostsRecord: a chat's first binding reads the Host's
// record of it: the chat's inbox opens under the recorded title when the
// call carries none, and names the recorded chat it continues.
func TestChatOpensWithTheHostsRecord(t *testing.T) {
	shortenAgentTiming(t)
	runtime := newChaosRuntime()
	const application, source = "example-integration", "source-1"
	_, diagnosticContext, _ := mainDiagnosticFixture(t)
	ctx, cancel := context.WithCancel(diagnosticContext)
	defer cancel()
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
		done <- hostChatServe(recordHost{}, nil)(ctx, gateway.NewServer(b), b, agentServe{transport: st})
	}()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "host", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { session.Close(); cancel(); <-done }()
	call := func() (string, bool) {
		params := &mcp.CallToolParams{Name: ToolChatStart, Arguments: map[string]any{}}
		params.SetMeta(map[string]any{"example/chat": "chat-1"})
		out, err := session.CallTool(ctx, params)
		if err != nil {
			t.Fatal(err)
		}
		return out.Content[0].(*mcp.TextContent).Text, out.IsError
	}
	text, failed := call()
	for failed && ctx.Err() == nil && strings.Contains(text, "unavailable") {
		text, failed = call()
	}
	if failed {
		t.Fatalf("start: %s", text)
	}
	runtime.mu.Lock()
	titled := false
	for _, claim := range runtime.chatBindings {
		titled = titled || claim.ChatID == "chat-1" && claim.ChatTitle == "Recorded chat-1"
	}
	runtime.mu.Unlock()
	if !titled {
		t.Fatal("the chat's mailbox does not carry the recorded title")
	}
	b.chatMu.Lock()
	predecessor := b.chatPredecessor
	b.chatMu.Unlock()
	if predecessor != "chat-0" {
		t.Fatalf("the chat continues %q, want chat-0", predecessor)
	}
}

// TestPersonTurnReadsTheHostsRecordAgain: a chat renamed in its program
// carries the new title after the person's next turn.
func TestPersonTurnReadsTheHostsRecordAgain(t *testing.T) {
	shortenAgentTiming(t)
	runtime := newChaosRuntime()
	const application, source = "example-integration", "source-1"
	_, diagnosticContext, _ := mainDiagnosticFixture(t)
	ctx, cancel := context.WithCancel(diagnosticContext)
	defer cancel()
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
	title := new(atomic.Value)
	title.Store("First title")
	st, ct := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() {
		done <- hostChatServe(renamedHost{title: title}, nil)(ctx, gateway.NewServer(b), b, agentServe{transport: st})
	}()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "host", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { session.Close(); cancel(); <-done }()
	call := func(name string, arguments map[string]any) (string, bool) {
		params := &mcp.CallToolParams{Name: name, Arguments: arguments}
		params.SetMeta(map[string]any{"example/chat": "chat-1"})
		out, err := session.CallTool(ctx, params)
		if err != nil {
			t.Fatal(err)
		}
		return out.Content[0].(*mcp.TextContent).Text, out.IsError
	}
	text, failed := call(ToolChatStart, map[string]any{})
	for failed && ctx.Err() == nil && strings.Contains(text, "unavailable") {
		text, failed = call(ToolChatStart, map[string]any{})
	}
	if failed {
		t.Fatalf("start: %s", text)
	}
	chatTitle := func() string {
		b.chatMu.Lock()
		receiver := b.chatReceiver
		b.chatMu.Unlock()
		receiver.status.routingMu.Lock()
		defer receiver.status.routingMu.Unlock()
		return receiver.status.chatTitle
	}
	if got := chatTitle(); got != "First title" {
		t.Fatalf("title at start %q", got)
	}
	title.Store("Renamed")
	call("oa_messages_watch", map[string]any{"wait_ms": 0})
	if got := chatTitle(); got != "First title" {
		t.Fatalf("a watch call without a person's turn read the record: %q", got)
	}
	call("oa_messages_watch", map[string]any{"wait_ms": 0, "turn": "person"})
	if got := chatTitle(); got != "Renamed" {
		t.Fatalf("title after the person's turn %q, want Renamed", got)
	}
}

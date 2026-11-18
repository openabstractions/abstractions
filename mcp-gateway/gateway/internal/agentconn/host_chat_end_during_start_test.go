package agentconn

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	facade "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// A chat that ends while its start waits for the chat's admission is not
// answered as open, even when that admission lands after the end: after the
// wait, the start finds the chat gone.
func TestAChatEndedDuringItsStartIsNotAnsweredOpen(t *testing.T) {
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
	admit := b.chatPresence
	entered, gate := make(chan *messagesInboxStatus, 1), make(chan struct{})
	b.chatPresence = func(ctx context.Context, contextName string, status *messagesInboxStatus, ready func(string), readmit bool) error {
		select {
		case entered <- status:
		default:
		}
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
		return admit(ctx, contextName, status, ready, readmit)
	}
	st, ct := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() {
		done <- hostChatServe(metaHost{})(ctx, gateway.NewServer(b), b, agentServe{transport: st})
	}()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "host", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { session.Close(); cancel(); <-done }()
	call := func(name string) (string, bool) {
		params := &mcp.CallToolParams{Name: name, Arguments: map[string]any{}}
		params.SetMeta(map[string]any{"example/chat": "chat-1"})
		out, err := session.CallTool(ctx, params)
		if err != nil {
			t.Error(err)
			return "", true
		}
		return out.Content[0].(*mcp.TextContent).Text, out.IsError
	}
	type answer struct {
		text   string
		failed bool
	}
	started := make(chan answer, 1)
	go func() {
		text, failed := call(ToolChatStart)
		started <- answer{text, failed}
	}()
	var status *messagesInboxStatus
	select {
	case status = <-entered:
	case <-ctx.Done():
		t.Fatal("the chat's receiver never began its admission")
	}
	if text, failed := call(ToolChatEnd); failed || !strings.Contains(text, `"ended"`) {
		t.Fatalf("end: %s", text)
	}
	// The admission the presence made as the chat ended lands after the end.
	status.admission.Confirm(time.Now().Add(agentPresenceLease))
	close(gate)
	got := <-started
	if !got.failed || strings.Contains(got.text, `"observed"`) {
		t.Fatalf("a chat that ended during its start was answered open: %s", got.text)
	}
}

package agentconn

import (
	"context"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	facade "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// A chat's first inbox open can reach the Claude helper before the Mod has
// bound the chat. Under the call's admission deadline it waits for that
// binding and opens the chat's inbox; without one it answers at once.
func TestClaudeInboxOpenBeforeBindingWaitsForTheChat(t *testing.T) {
	runtime := newChaosRuntime()
	_, diagnosticContext, _ := mainDiagnosticFixture(t)
	const source, id = "claude-source-early", "local_e9343ad9"
	t.Setenv("CLAUDE_CODE_SESSION_ID", id)
	ctx, cancel := context.WithCancel(diagnosticContext)
	defer cancel()
	presence, err := runtime.Announce(ctx, facade.ApplicationPresence{Application: "oa-claude-integration", LeaseMs: 60000, Contexts: []facade.ApplicationContext{{Name: source}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runtime.InboxOpenChat(presence.Instance, source, "", msg.ChatBinding{}); err != nil {
		t.Fatal(err)
	}
	b := &messagesBackend{application: "oa-claude-integration", instance: presence.Instance, contextName: source, native: func(context.Context) (nativeMessages, error) { return runtime, nil }}
	configureInertChatPresence(b, runtime)
	st, ct := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- runClaudeChatServer(ctx, gateway.NewServer(b), b, st) }()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		client.Close()
		cancel()
		<-done
	}()
	for !b.requireChatSet() {
		time.Sleep(time.Millisecond)
	}
	if unbound, err := b.MessagesInboxOpen(ctx, gateway.MessagesOpenInput{}); err != nil || unbound.Outcome != msg.OutcomeUnavailable {
		t.Fatal("a call without a deadline waited or invented receiving", unbound, err)
	}
	opened := make(chan msg.InboxChange, 1)
	go func() {
		call, _ := agentAdmissionUntil(ctx)
		out, err := b.MessagesInboxOpen(call, gateway.MessagesOpenInput{})
		if err != nil {
			out = msg.InboxChange{}
		}
		opened <- out
	}()
	// The call waits on the binding before the Mod's start arrives.
	for !b.awaitingBinding() {
		time.Sleep(time.Millisecond)
	}
	out, err := client.CallTool(ctx, &mcp.CallToolParams{Name: claudeSessionStartTool, Arguments: map[string]any{}})
	if err != nil || out.IsError {
		t.Fatal(out, err)
	}
	select {
	case change := <-opened:
		if change.Outcome != msg.OutcomeOpened {
			t.Fatal("early inbox open did not open the bound chat", change)
		}
	case <-time.After(agentToolAdmissionWait + time.Second):
		t.Fatal("early inbox open did not return within its admission deadline")
	}
}

func (b *messagesBackend) awaitingBinding() bool {
	b.chatMu.Lock()
	defer b.chatMu.Unlock()
	return b.chatBound != nil
}

func (b *messagesBackend) requireChatSet() bool {
	b.chatMu.Lock()
	defer b.chatMu.Unlock()
	return b.requireChat
}

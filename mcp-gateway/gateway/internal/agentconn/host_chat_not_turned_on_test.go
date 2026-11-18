package agentconn

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	facade "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
)

// An open host chat whose connection the runtime refuses at announce because
// its app is not turned on answers every message tool with state
// not_turned_on and the sentence naming the app, as soon as the runtime has
// refused again. The first call after Turn on is served.
func TestHostChatOfAnAppNotTurnedOnNamesTurnOn(t *testing.T) {
	shortenAgentTiming(t)
	saved := applicationTitle.Load()
	t.Cleanup(func() { applicationTitle.Store(saved) })
	SetApplicationTitle("Example")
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
	admission := newAgentToolAdmission()
	admission.Supervise()
	admission.Confirm(time.Now().Add(testBound(t)))
	b.status = &messagesInboxStatus{admission: admission}
	configureInertChatPresence(b, runtime)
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
		t.Helper()
		params := &mcp.CallToolParams{Name: name, Arguments: map[string]any{}}
		params.SetMeta(map[string]any{"example/chat": "chat-1"})
		out, err := session.CallTool(ctx, params)
		if err != nil {
			t.Fatal(err)
		}
		return out.Content[0].(*mcp.TextContent).Text, out.IsError
	}
	text, failed := call(ToolChatStart)
	for failed && ctx.Err() == nil && strings.Contains(text, "unavailable") {
		text, failed = call(ToolChatStart)
	}
	if failed {
		t.Fatalf("start: %s", text)
	}

	// The connection's presence owner: each request tries again and meets
	// the runtime's answer of that moment.
	refusal := chatpresence.At(chatpresence.StepAnnounce, &chatpresence.AnnounceOutcomeError{Outcome: facade.ApplicationOutcomeForbidden, Reason: appNotTurnedOnReason})
	admission.RecordRefusal(refusal, false, true)
	var on atomic.Bool
	var retries atomic.Int32
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-admission.Wanted():
				retries.Add(1)
				if on.Load() {
					admission.Confirm(time.Now().Add(testBound(t)))
				} else {
					admission.RecordRefusal(refusal, false, true)
				}
			}
		}
	}()
	for _, name := range []string{gateway.ToolMessagesInboxesList, gateway.ToolMessagesInboxOpen} {
		before := retries.Load()
		text, failed := call(name)
		if !failed || !strings.Contains(text, `"state":"not_turned_on"`) || !strings.Contains(text, "Example is not turned on in OpenAbstractions yet.") {
			t.Fatalf("%s while the app is not turned on: failed=%t %s", name, failed, text)
		}
		if retries.Load() == before {
			t.Fatalf("%s answered without asking the runtime again", name)
		}
	}
	on.Store(true)
	if text, failed := call(gateway.ToolMessagesInboxesList); failed || strings.Contains(text, "not_turned_on") {
		t.Fatalf("the first call after Turn on: failed=%t %s", failed, text)
	}
}

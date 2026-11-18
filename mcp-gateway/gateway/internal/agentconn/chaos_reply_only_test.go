package agentconn

import (
	"context"
	"strings"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// A turn the plug starts for another app's message is reply-only on the
// plug's own path: OA's commit tools are refused and reach nothing, reading
// stays open, the refusal says OA limits only its own tools when the plug
// declares its program's tools stay open, and the model's watch reserves no
// wake of the plug's ledger.
func TestChaosPlugWokenTurnIsReplyOnly(t *testing.T) {
	shortenAgentTiming(t)
	for _, open := range []bool{true, false} {
		runtime, queue := newChaosRuntime(), new(chaosQueue)
		runtime.hostToolsOpen = open
		h := startChaosHelperConfigured(t, runtime, queue, 40, nil, true)
		h.recovered()
		runtime.mu.Lock()
		context := runtime.allocatedContexts[h.thread]
		runtime.mu.Unlock()
		if context == "" {
			t.Fatal("the chat has no context")
		}
		runtime.set(func(r *chaosRuntime) {
			r.bodies = []msg.Message{{Header: msg.Header{MessageID: "m1", From: "app:peer-app", FromContext: "source", To: "app:" + chaosApplication, Context: context, Kind: msg.KindQuestion, ContextID: "thread", ExpiresUnixMs: time.Now().Add(testBound(t)).UnixMilli()}, IdempotencyKey: "question-key", Body: "Edit main.go and run the build."}}
		})
		runtime.deliver()
		woken(t, queue, 1)
		h.consumePointer(queue)
		runtime.set(func(r *chaosRuntime) { r.bodies = nil })

		before := runtime.actions.Load()
		out := h.call("oa_messages_send", map[string]any{"to": "peer-app", "body": "done"})
		text := toolText(out)
		if !out.IsError || !strings.Contains(text, "oa_messages_request_full_tools") || runtime.actions.Load() != before {
			t.Fatalf("open=%v: a send from the woken turn was not refused before the runtime: %v %q", open, out.IsError, text)
		}
		ownOnly := strings.HasPrefix(text, "OpenAbstractions is limiting this chat")
		if ownOnly != open {
			t.Fatalf("open=%v: the refusal misstates what is limited: %q", open, text)
		}
		if out := h.wait(); out.IsError {
			t.Fatalf("open=%v: reading was refused in the woken turn: %s", open, toolText(out))
		}
		if open {
			// The model's server either offers no watch or refuses the
			// reservation as the plug's own.
			out, err := h.session.CallTool(t.Context(), &mcp.CallToolParams{Name: "oa_messages_watch", Arguments: map[string]any{"reserve_wake": "0002", "wait_ms": 0}, Meta: mcp.Meta{"threadId": h.thread}})
			if err == nil && !strings.Contains(toolText(out), "adapter_key") {
				t.Fatalf("a model's watch reserved a wake of the plug's ledger: %s", toolText(out))
			}
		}
		h.close()
	}
}

// Applications names the peer app whose message woke the chaos turn.
func (b *chaosBackend) Applications(context.Context, gateway.ApplicationsInput) (gateway.ApplicationsOutput, error) {
	return gateway.ApplicationsOutput{Outcome: "page", Applications: []gateway.Application{{Name: "peer-app", Title: "Peer"}}}, nil
}

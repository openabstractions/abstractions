package agentconn

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// A woken turn declares every page with messages it hands out: the ticketed
// read, a later read and the replay of a kept page. The kept page itself is
// no hand-out and gets no declaration, and after the turn's end signal a
// read declares nothing.
func TestWokenTurnReplayedKeptPageCommits(t *testing.T) {
	note := func(id string) wire.Message {
		return wire.Message{Header: wire.Header{MessageID: id, From: "app:peer", FromContext: "source", To: "app:self", Context: "kept", Kind: wire.KindNote, ContextID: "thread", ExpiresUnixMs: 2000}, IdempotencyKey: id, Body: "hello"}
	}
	p := &messagesProbe{page: wire.Page{Outcome: wire.OutcomePage, Cursor: "c1", Messages: []wire.Message{note("m1")}}}
	b := &messagesBackend{instance: "actual", contextName: "kept", native: func(context.Context) (nativeMessages, error) {
		return wire.NewMessagesClient(&wire.MessagesDispatcher{Handler: p}), nil
	}}
	b.wakeConfirm = func(_ context.Context, ticket string) (string, bool, error) { return "w1", ticket == "0123abcd", nil }
	if out, err := b.MessagesWait(context.Background(), gateway.MessagesWaitInput{WakeTicket: "0123abcd"}); err != nil || len(out.Messages) != 1 {
		t.Fatal(out, err)
	}
	if !slices.Equal(p.turnWakes, []string{"w1"}) {
		t.Fatalf("the ticketed read declared %v", p.turnWakes)
	}
	// The host cancels the next read after the runtime answered it.
	p.page = wire.Page{Outcome: wire.OutcomePage, Cursor: "c2", Messages: []wire.Message{note("m2")}}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := b.MessagesWait(cancelled, gateway.MessagesWaitInput{After: "c1"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.turnWakes, []string{"w1"}) {
		t.Fatalf("a kept page was declared: %v", p.turnWakes)
	}
	// The replay hands the kept page out, and it is declared.
	if out, err := b.MessagesWait(context.Background(), gateway.MessagesWaitInput{After: "c1"}); err != nil || out.Cursor != "c2" {
		t.Fatal(out, err)
	}
	if !slices.Equal(p.turnWakes, []string{"w1", "w1"}) {
		t.Fatalf("the replayed page was not declared: %v", p.turnWakes)
	}
	// An empty page is no hand-out.
	p.page = wire.Page{Outcome: wire.OutcomePage, Cursor: "c2", Messages: []wire.Message{}}
	if _, err := b.MessagesWait(context.Background(), gateway.MessagesWaitInput{After: "c2"}); err != nil || len(p.turnWakes) != 2 {
		t.Fatalf("an empty page was declared: %v %v", p.turnWakes, err)
	}
	b.unansweredPages().endTurn("kept")
	p.page = wire.Page{Outcome: wire.OutcomePage, Cursor: "c3", Messages: []wire.Message{note("m3")}}
	if _, err := b.MessagesWait(context.Background(), gateway.MessagesWaitInput{After: "c2"}); err != nil || len(p.turnWakes) != 2 {
		t.Fatalf("a read after the turn's end was declared: %v %v", p.turnWakes, err)
	}
}

// A page of ten 8,192-byte bodies under Claude Code's default limit of
// 25,000 tokens comes in parts. Each part fits the limit, carries the
// previous cursor and says that more waits; a turn that ends after the
// first part declared nothing, so the runtime commits nothing. The last
// part carries the page's cursor and is the one hand-out declared.
func TestWokenTurnPageAboveHostLimitComesInParts(t *testing.T) {
	const application, limit = "parts-agent", 25000
	previous := hosted.Load()
	hosted.Store(&hostedAgent{application: application, agent: agentValue{resultLimit: limit}})
	t.Cleanup(func() { hosted.Store(previous) })
	body := strings.Repeat("x", 8192)
	var messages []wire.Message
	for i := range 10 {
		id := fmt.Sprintf("m%d", i)
		messages = append(messages, wire.Message{Header: wire.Header{MessageID: id, From: "app:peer", FromContext: "source", To: "app:" + application, Context: "kept", Kind: wire.KindNote, ContextID: "thread", ExpiresUnixMs: 2000}, IdempotencyKey: id, Body: body})
	}
	p := &messagesProbe{page: wire.Page{Outcome: wire.OutcomePage, Cursor: "c1", Messages: messages}}
	b := &messagesBackend{application: application, instance: "actual", contextName: "kept", native: func(context.Context) (nativeMessages, error) {
		return wire.NewMessagesClient(&wire.MessagesDispatcher{Handler: p}), nil
	}}
	b.wakeConfirm = func(_ context.Context, ticket string) (string, bool, error) { return "w1", ticket == "0123abcd", nil }
	s, err := newGatewayServer(t.Context(), b, true, false)
	if err != nil {
		t.Fatal(err)
	}
	st, ct := mcp.NewInMemoryTransports()
	if _, err := s.Connect(t.Context(), st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "claude", Version: "1"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	read := func(args map[string]any) (wire.Page, string) {
		t.Helper()
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: gateway.ToolMessagesRead, Arguments: args})
		if err != nil || res.IsError {
			t.Fatal(res, err)
		}
		raw, _ := json.Marshal(res)
		if len(raw) > limit {
			t.Fatalf("a result of %d bytes passed the limit of %d", len(raw), limit)
		}
		var page wire.Page
		encoded, _ := json.Marshal(res.StructuredContent)
		if err := json.Unmarshal(encoded, &page); err != nil {
			t.Fatal(err)
		}
		return page, res.Content[0].(*mcp.TextContent).Text
	}
	first, text := read(map[string]any{"wake_ticket": "0123abcd"})
	if len(first.Messages) == 0 || len(first.Messages) == 10 || first.Cursor != "" || !strings.Contains(text, "More messages of this page wait") {
		t.Fatalf("the first part holds %d messages under cursor %q", len(first.Messages), first.Cursor)
	}
	if len(p.turnWakes) != 0 {
		t.Fatalf("the first part was declared: %v", p.turnWakes)
	}
	got := len(first.Messages)
	for got < 10 {
		page, text := read(map[string]any{})
		got += len(page.Messages)
		last := got == 10
		if last != (page.Cursor == "c1") || last == strings.Contains(text, "More messages of this page wait") {
			t.Fatalf("part ending at %d carries cursor %q", got, page.Cursor)
		}
		if want := 0; last {
			want = 1
			if len(p.turnWakes) != want {
				t.Fatalf("the last part made %v declarations", p.turnWakes)
			}
		} else if len(p.turnWakes) != want {
			t.Fatalf("a leading part was declared: %v", p.turnWakes)
		}
	}
	if p.calls != 1 || got != 10 {
		t.Fatalf("%d messages in %d runtime reads", got, p.calls)
	}
}

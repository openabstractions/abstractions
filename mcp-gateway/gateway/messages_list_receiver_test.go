package gateway

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// receiverListFixture stands in for the runtime listing: a local listing
// refuses a receiver, as messages@1 does, and pages the chats of every agent.
type receiverListFixture struct {
	messageFixture
	pages   map[string]wire.InboxPage
	queries []MessagesListInput
}

func (b *receiverListFixture) MessagesInboxesList(_ context.Context, in MessagesListInput) (wire.InboxPage, error) {
	b.queries = append(b.queries, in)
	if in.Receiver != "" {
		return wire.InboxPage{Outcome: wire.OutcomeInvalid, Inboxes: []wire.Inbox{}}, nil
	}
	return b.pages[in.Cursor], nil
}

func TestMessagesInboxesListWithReceiverListsThatAgentsChats(t *testing.T) {
	b := &receiverListFixture{
		messageFixture: messageFixture{Backend: &fixtureBackend{}},
		pages: map[string]wire.InboxPage{
			"": {Outcome: wire.OutcomePage, Cursor: "next-page",
				Inboxes:         []wire.Inbox{{Program: "app:oa-claude-integration", Context: "chat-claude", Revision: "r"}},
				NeedsPermission: []wire.AgentApplication{{Program: "app:oa-codex-integration", Title: "Codex"}}},
			"next-page": {Outcome: wire.OutcomePage, Cursor: "last-page",
				Inboxes: []wire.Inbox{
					{Program: "app:oa-claude-integration", Context: "chat-claude-2", Revision: "r"},
					{Program: "app:oa-opencode-integration", Context: "chat-opencode-1", Revision: "r"},
					{Program: "app:oa-opencode-integration", Context: "chat-opencode-2", Revision: "r"},
				}},
			"last-page": {Outcome: wire.OutcomePage,
				Inboxes: []wire.Inbox{{Program: "app:oa-opencode-integration", Context: "chat-opencode-3", Revision: "r"}}},
		},
	}
	_, session := connected(t, b, "native-caller", "2025-11-25")
	list := func(args map[string]any) (*mcp.CallToolResult, wire.InboxPage) {
		t.Helper()
		out, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: ToolMessagesInboxesList, Arguments: args})
		if err != nil || out.IsError {
			t.Fatal(out, err)
		}
		page, err := wire.DecodeInboxPage([]byte(out.Content[0].(*mcp.TextContent).Text))
		if err != nil {
			t.Fatal(err)
		}
		return out, *page
	}
	first, page := list(map[string]any{"receiver": "OpenCode"})
	if page.Outcome != wire.OutcomePage || page.Cursor != "last-page" || len(page.Inboxes) != 2 ||
		page.Inboxes[0].Context != "chat-opencode-1" || page.Inboxes[1].Context != "chat-opencode-2" {
		t.Fatal("OpenCode title listing", first.Content, page)
	}
	if len(page.NeedsPermission) != 0 {
		t.Fatal("another agent's permission row leaked", page.NeedsPermission)
	}
	second, page := list(map[string]any{"receiver": "app:oa-opencode-integration", "cursor": "last-page"})
	if page.Outcome != wire.OutcomePage || page.Cursor != "" || len(page.Inboxes) != 1 || page.Inboxes[0].Context != "chat-opencode-3" {
		t.Fatal("OpenCode app listing", second.Content, page)
	}
	for _, receiver := range []string{"Nobody", "app:nobody"} {
		out, page := list(map[string]any{"receiver": receiver})
		if page.Outcome != wire.OutcomeInvalid || page.Reason != MessagesListReceiverUnknown || len(page.Inboxes) != 0 {
			t.Fatal("unknown receiver", receiver, out.Content)
		}
		if len(out.Content) != 2 || !strings.Contains(out.Content[1].(*mcp.TextContent).Text, `"`+receiver+`"`) ||
			!strings.Contains(out.Content[1].(*mcp.TextContent).Text, "No agent or app named") {
			t.Fatal("unknown receiver lacks a plain answer", receiver, out.Content)
		}
	}
	if len(b.queries) != 2+1+3+3 {
		t.Fatalf("queries %d: %+v", len(b.queries), b.queries)
	}
	for _, q := range b.queries {
		if q.Receiver != "" {
			t.Fatal("receiver reached the local runtime listing", q)
		}
	}
}

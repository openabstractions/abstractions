package gateway

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

type messageWaitClampFixture struct {
	messageFixture
	got int64
}

func (b *messageWaitClampFixture) MessagesWait(_ context.Context, in MessagesWaitInput) (wire.Page, error) {
	b.got = in.WaitMs
	return wire.Page{Outcome: wire.OutcomePage, Cursor: "c", Messages: []wire.Message{}, Headers: []wire.Header{}}, nil
}

// A wait above the maximum waits the maximum and names the limit.
func TestMessagesWaitAboveMaximumWaitsTheMaximumAndSaysSo(t *testing.T) {
	b := &messageWaitClampFixture{messageFixture: messageFixture{Backend: &fixtureBackend{}}}
	_, session := connected(t, b, "arbitrary-client", "2025-11-25")
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: ToolMessagesWait, Arguments: MessagesWaitInput{WaitMs: 45000}})
	if err != nil || result.IsError {
		t.Fatal(result, err)
	}
	if b.got != MessagesWaitMaxMs {
		t.Fatal("backend wait", b.got)
	}
	text := ""
	for _, c := range result.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text += tc.Text
		}
	}
	if !strings.Contains(text, "wait_ms 45000 is above the 30000 maximum") {
		t.Fatal(len(result.Content), text)
	}
}

// A sent result whose chat has no live connector says only what is known
// at the send: the chat is not open now and the message is kept. It makes
// no claim about whether the chat is woken later.
func TestMessagesSendNotLiveReasonIsPlain(t *testing.T) {
	for _, reason := range []string{"receiver_lapsed", "receiver_withdrawn"} {
		r := sendResultContent(agentNamesOf(&fixtureBackend{}), wire.SendResult{Outcome: wire.OutcomeSent, ReceiverWatching: true, Reason: reason, ChatTitle: "Prepare release"}, MessagesSendInput{})
		text := ""
		for _, c := range r.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				text += tc.Text
			}
		}
		if !strings.Contains(text, `"Prepare release" has no open connection to OpenAbstractions right now. The message is kept`) {
			t.Fatal(reason, text)
		}
		for _, claim := range []string{"nothing wakes", "next use"} {
			if strings.Contains(text, claim) {
				t.Fatalf("%s: the text claims %q: %s", reason, claim, text)
			}
		}
	}
}

// A forbidden send always names its cause.
func TestMessagesSendForbiddenNamesTheCause(t *testing.T) {
	for reason, want := range map[string]string{"receiver_not_enrolled": "keep", "": "none given"} {
		r := sendResultContent(agentNamesOf(&fixtureBackend{}), wire.SendResult{Outcome: wire.OutcomeForbidden, Reason: reason}, MessagesSendInput{})
		text := ""
		for _, c := range r.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				text += tc.Text
			}
		}
		if !strings.Contains(text, "Nothing was sent.") || !strings.Contains(text, want) {
			t.Fatal(reason, text)
		}
	}
}

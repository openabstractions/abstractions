package gateway

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// Every sent message tells the sender to continue: the reply comes by
// itself, whatever reason an older runtime names.
func TestSentMessageSaysTheChatSeesItAtItsNextTurn(t *testing.T) {
	said := func(names AgentNames, out wire.SendResult, args MessagesSendInput) string {
		last := ""
		for _, c := range sendResultContent(names, out, args).Content {
			if text, ok := c.(*mcp.TextContent); ok && text.Text != "" && text.Text[0] != '{' {
				last = text.Text
			}
		}
		return last
	}
	to := MessagesSendInput{To: "app:oa-codex-integration"}
	for _, reason := range []string{""} {
		out := wire.SendResult{Outcome: wire.OutcomeSent, MessageID: "m1", Reason: reason, ReceiverWatching: reason == ""}
		if got := said(testAgents{}, out, to); got != "Sent to Codex. Continue; its reply comes to this chat by itself." {
			t.Fatalf("%q: %q", reason, got)
		}
		if got := said(noAgentNames{}, out, to); got != "Sent to the receiving chat. Continue; its reply comes to this chat by itself." {
			t.Fatalf("%q without names: %q", reason, got)
		}
	}
	titled := wire.SendResult{Outcome: wire.OutcomeSent, MessageID: "m1", ChatTitle: "Release"}
	if got := said(testAgents{}, titled, to); got != `Sent to "Release". Continue; its reply comes to this chat by itself.` {
		t.Fatalf("a titled chat: %q", got)
	}
}

// A chat OA cannot wake: the sender reads the next-turn sentence and why,
// with what fixes it, for each reason.
func TestSentToABlockedChatSaysWhy(t *testing.T) {
	to := MessagesSendInput{To: "app:oa-codex-integration"}
	for reason, want := range map[wire.WakeBlocked]string{
		wire.WakeBlockedHelperUnsigned:       "Codex sees it at its next turn. OA can't wake this chat because its connector isn't signed; reinstall the Codex integration to fix it.",
		wire.WakeBlockedHelperOtherPublisher: "Codex sees it at its next turn. OA can't wake this chat because another publisher signed its connector; reinstall the Codex integration to fix it.",
		wire.WakeBlockedHelperMissing:        "Codex sees it at its next turn. OA can't wake this chat because its connector is missing; reinstall the Codex integration to fix it.",
		wire.WakeBlockedWakeFailed:           "Codex sees it at its next turn. OA couldn't wake this chat, so it reads the message when someone next uses it.",
		wire.WakeBlockedWakeUnsupported:      "Codex sees it at its next turn. This chat's app can't start a turn by itself, so the chat reads the message when someone next uses it.",
	} {
		out := wire.SendResult{Outcome: wire.OutcomeSent, MessageID: "m1", WakeBlocked: &reason}
		found := false
		for _, c := range sendResultContent(testAgents{}, out, to).Content {
			if text, ok := c.(*mcp.TextContent); ok && text.Text == want {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: no %q", reason, want)
		}
	}
	// Without a title the sentence names the app.
	missing := wire.WakeBlockedHelperMissing
	out := wire.SendResult{Outcome: wire.OutcomeSent, MessageID: "m1", WakeBlocked: &missing}
	want := `reinstall the "oa-codex-integration" to fix it.`
	found := false
	for _, c := range sendResultContent(noAgentNames{}, out, to).Content {
		if text, ok := c.(*mcp.TextContent); ok && strings.HasSuffix(text.Text, want) {
			found = true
		}
	}
	if !found {
		t.Errorf("untitled: no %q", want)
	}
}

// A closed receiving chat: the sender reads one sentence that names no app,
// and the words older runtimes answer read the same.
func TestReceiverClosedTextNamesNoApp(t *testing.T) {
	to := MessagesSendInput{To: "app:oa-codex-integration"}
	for _, reason := range []string{"receiver_closed", "opencode_closed", "codex_closed"} {
		out := wire.SendResult{Outcome: wire.OutcomeSent, MessageID: "m1", Reason: reason, ChatTitle: "Release"}
		var texts []string
		for _, c := range sendResultContent(testAgents{}, out, to).Content {
			if text, ok := c.(*mcp.TextContent); ok && text.Text != "" && text.Text[0] != '{' {
				texts = append(texts, text.Text)
			}
		}
		want := []string{`Tell the person the chat title the result names: "Release".`, `Sent to "Release". Continue; its reply comes to this chat by itself.`,
			"The receiving app is closed; the message waits until it opens. OA tells you if it expires unread."}
		if strings.Join(texts, "\n") != strings.Join(want, "\n") {
			t.Fatalf("%q: %q", reason, texts)
		}
	}
	for _, word := range []string{"context_closed", "question_closed", "connection_closed", "reply_connection_closed", "app_closed"} {
		if got := formerReason(word); got != word {
			t.Fatalf("%s read as %q", word, got)
		}
	}
}

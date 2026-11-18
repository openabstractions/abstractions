package gateway

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// A subject over 80 characters reaches the native service shortened at a
// character boundary, with its full text as the body's first line. A body
// over 8192 bytes is refused with nothing prepared or sent.
func TestALongSubjectIsShortenedAndKept(t *testing.T) {
	prepared := MessagesSendInput{To: "app:oa-claude-integration", Context: "chat-ab33", Kind: "question", Body: "hi", IdempotencyKey: "native-key", ExpiresUnixMs: 1900000000000, AnswerByUnixMs: 1899999999000}
	b := &receiverSendFixture{messageCorpusFixture: messageCorpusFixture{messageFixture: messageFixture{Backend: &fixtureBackend{}}, prepared: prepared, result: wire.SendResult{Outcome: wire.OutcomeSent, MessageID: "m"}}}
	_, session := connected(t, b, "native-caller", "2025-11-25")
	subject := strings.Repeat("ü", 79) + "ẞ and the rest of a long subject"
	r, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: ToolMessagesSend, Arguments: map[string]any{"receiver": "Claude", "subject": subject, "body": "hi"}})
	if err != nil || r.IsError {
		t.Fatal(r, err)
	}
	got := b.prepareInputs[0]
	if utf8.RuneCountInString(got.Subject) != 80 || !strings.HasSuffix(got.Subject, "…") || !utf8.ValidString(got.Subject) || got.Body != subject+"\nhi" {
		t.Fatalf("subject %q body %q", got.Subject, got.Body)
	}

	r, err = session.CallTool(t.Context(), &mcp.CallToolParams{Name: ToolMessagesSend, Arguments: map[string]any{"receiver": "Claude", "body": strings.Repeat("x", 8193)}})
	if err != nil || r.IsError {
		t.Fatal(r, err)
	}
	out, rest := sendResultText(t, r)
	if out.Outcome != wire.OutcomeInvalid || rest != "The message is over 8192 bytes. Send it in parts." || len(b.prepareInputs) != 1 || b.prepares != 1 {
		t.Fatal(out, rest, b.prepares)
	}
}

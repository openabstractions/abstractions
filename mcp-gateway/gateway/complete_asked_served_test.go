package gateway

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
)

// A completion served by a sibling of the asked model prints one line naming both.
func TestChat3MCPPrintsAskedAndServedWhenTheyDiffer(t *testing.T) {
	admission := ffChatAdmission()
	admission.Model, admission.PreferredModel = "qwen3:8b-q2_K", "qwen3:8b"
	f := &chat3CompleteFixture{epoch: "epoch", admission: admission, pages: []wire.ChatPage{chat3CompletionPage(0)}}
	cs, _, closeSession := connectedFFMCP(t, f, chat3CompletionOwner(t), nil)
	result, out := call[CompleteOutput](t, cs, ToolComplete, CompleteInput{Model: "qwen3:8b", Prompt: "p", Hosting: "local"})
	closeSession()
	text := result.Content[0].(*mcp.TextContent).Text
	if out.Model != "qwen3:8b-q2_K" || !strings.Contains(text, "Asked for qwen3:8b; qwen3:8b-q2_K answered.") {
		t.Fatalf("model %q text %q", out.Model, text)
	}
}

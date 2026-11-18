package agentconn

import (
	"fmt"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// retiredAnsweringTools are the connector tools that answered for the person
// before action approvals; no connector lists or serves them.
var retiredAnsweringTools = []string{"oa_asks_request_answering", "oa_asks_answer", "oa_asks_answer_choice", "oa_asks_list_answerable", "oa_asks_list_choices"}

// Every agent helper, through the production server composition over stdio,
// lists none of the retired answering tools and answers a call to one with
// an error. The Messages receiver tools stay listed.
func TestConnectorOffersNoRetiredAnsweringTools(t *testing.T) {
	shortenAgentTiming(t)
	for i, application := range []string{"oa-claude-integration", "oa-codex-integration", "oa-opencode-integration"} {
		t.Run(application, func(t *testing.T) {
			h := startChaosHelper(t, newChaosRuntime(), new(chaosQueue), i, application, fmt.Sprintf("ses_retired_%d", i))
			listed, err := gateway.DiscloseAll(t.Context(), h.session)
			if err != nil {
				t.Fatal(err)
			}
			names := map[string]bool{}
			for _, tool := range listed {
				names[tool.Name] = true
			}
			for _, name := range retiredAnsweringTools {
				if names[name] {
					t.Fatal("helper lists", name)
				}
				out, err := h.session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{"id": "q", "option": "allow", "limit": 1}})
				if err == nil && (out == nil || !out.IsError) {
					t.Fatal(name, "answered", out)
				}
			}
			for _, name := range gateway.MessagesReceiverToolNames() {
				if !names[name] {
					t.Fatal("helper lost", name)
				}
			}
		})
	}
}

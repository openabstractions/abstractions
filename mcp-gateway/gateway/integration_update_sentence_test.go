package gateway

import (
	"context"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
)

// A call that waits for an integration's update tells the person which
// OpenAbstractions integration is being updated when the command gave the
// title lookup, and says it plainly without it.
func TestIntegrationUpdateNamesTheIntegration(t *testing.T) {
	const named = "OpenAbstractions for ComfyUI is being updated. Try again once the update finishes."
	const plain = "An OpenAbstractions integration this needs is being updated. Try again once the update finishes."
	reason := JobSubmitOutput{Outcome: "unavailable", Reason: "host:integration_update:comfyui"}
	if got := refusalSentence(context.Background(), reason.Reason, "m", "chat"); got != plain {
		t.Fatalf("sentence without the lookup: %q", got)
	}
	before := IntegrationTitle
	IntegrationTitle = releases.TitleOf
	t.Cleanup(func() { IntegrationTitle = before })
	if got := refusalSentence(context.Background(), reason.Reason, "m", "chat"); got != named {
		t.Fatalf("sentence: %q", got)
	}
	if got := pictureRefusal("comfyui/flux", reason); got != named {
		t.Fatalf("picture sentence: %q", got)
	}
}

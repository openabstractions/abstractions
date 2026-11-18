package main

import (
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug"
)

// The description every agent integration's helper publishes passes the
// gateway's check, so its page shows the Turn on switch.
func TestTheIntegrationDescriptionPassesTheGatewayCheck(t *testing.T) {
	var result appmodel.DescriptionResult
	if err := appmodel.FromJSON(plug.Description(t.Context()), &result); err != nil || result.Description == nil {
		t.Fatalf("description: %v", err)
	}
	if err := validateApplicationV3Description(result.Description); err != nil {
		t.Fatalf("the gateway refuses the helper's description: %v", err)
	}
}

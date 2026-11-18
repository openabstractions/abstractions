//go:build windows || darwin || linux

package setup

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

func TestAgentImagePartiesAreTheIntegrationCatalogueHelpers(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "helper-source")
	if err := os.WriteFile(source, []byte("fixture native image"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, e := range integrations.All() {
		image, err := copyAgentImage(context.Background(), source, root, AgentParty(e.Name))
		if err != nil {
			t.Fatalf("catalogue integration %q refused: %v", e.Name, err)
		}
		image.Close()
	}
	if _, err := copyAgentImage(context.Background(), source, root, AgentParty("not-in-the-catalogue")); err == nil {
		t.Fatal("a party outside the integration catalogue got an image")
	}
	if _, err := holdAgentImageForReview(context.Background(), root, AgentParty("not-in-the-catalogue")); err == nil {
		t.Fatal("review held an image for a party outside the integration catalogue")
	}
}

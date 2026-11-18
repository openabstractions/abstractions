package agentconn

import (
	"bytes"
	"io"
	"os"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/startprofile"
)

// TestAgentStartRunsWithoutMemoryLimit: a recipe with zero starts without
// a cap on every platform. The
// Panel saves its earlier 2 GiB recipe with zero:
// TestPanelRecipeLosesOnlyItsOwnEarlierMemoryFigure.
func TestAgentStartRunsWithoutMemoryLimit(t *testing.T) {
	if os.Getenv("OA_AGENT_START_FIXTURE") == "unlimited" {
		_, _ = io.WriteString(os.Stdout, "started")
		os.Exit(0)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, profile := range []startprofile.Profile{{Model: "default"}} {
		var out bytes.Buffer
		err := runOwnedAgentStart(t.Context(), exe, t.TempDir(), []string{"-test.run=^TestAgentStartRunsWithoutMemoryLimit$"}, append(os.Environ(), "OA_AGENT_START_FIXTURE=unlimited"), &out, profile.MemoryBytes)
		if err != nil || out.String() != "started" {
			t.Fatalf("memory %d bytes: %v, %q", profile.MemoryBytes, err, out.String())
		}
	}
}

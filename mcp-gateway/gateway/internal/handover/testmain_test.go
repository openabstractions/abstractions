package handover

import (
	"os"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/personfolders"
)

// TestMain runs the relay's tests with every per-user folder inside a
// temporary folder.
func TestMain(m *testing.M) {
	os.Exit(personfolders.Main(m))
}

//go:build unix

package agentconn

import (
	"path/filepath"
	"testing"
)

func wakeTestEndpoint(t *testing.T) string {
	return filepath.Join(t.TempDir(), "runtime-v1.sock")
}

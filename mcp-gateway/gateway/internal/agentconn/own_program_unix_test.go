//go:build !windows

package agentconn

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/diagnostic"
)

// A helper started through a symbolic link, as from /opt/homebrew/bin, still
// opens its helper record.
func TestHelperStartedThroughALinkHasItsRecord(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "bin", "oa-helper")
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, link); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "state")
	if err := privatedir.Ensure(dir); err != nil {
		t.Fatal(err)
	}
	record := diagnostic.New(testCaller(t), dir, recordProgram(link))
	if record == nil {
		t.Fatal("a helper started through a link has no helper record")
	}
	record.Close()
}

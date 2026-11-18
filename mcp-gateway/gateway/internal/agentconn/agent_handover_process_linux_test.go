package agentconn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/programfiles"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
)

// A package update exchanges the running helper's whole folder in one step
// (programfiles.ExchangeFolder) and then removes the old folder, so the
// kernel names the running image "<staging>/<helper> (deleted)". The same
// host session then reaches the newer helper at the published path, which
// answers as a fresh helper does; the lifecycle record proves a second
// process answered. The app package's folder and the core's own tools folder
// are exchanged the same way. No runtime listens on the isolated endpoint.
func TestLinuxAgentHandoverAfterPackageFolderExchange(t *testing.T) {
	for _, folder := range []string{
		filepath.Join("integrations", "oa-claude-integration"),
		"tools",
	} {
		t.Run(filepath.Base(folder), func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "openabstractions")
			published := filepath.Join(root, folder)
			if err := os.MkdirAll(published, 0o755); err != nil {
				t.Fatal(err)
			}
			image := filepath.Join(published, "oa-claude-integration")
			copyHelperImage(t, image)
			if err := os.Chmod(image, 0o755); err != nil {
				t.Fatal(err)
			}
			endpoint := "ABSTRACTION_RUNTIME_ENDPOINT=" + filepath.Join(t.TempDir(), "absent.sock")
			p := startProcessHelper(t, image, "OA_AGENT_HELPER_PROCESS_FIXTURE=1", "OA_HANDOVER_TEST_ENROLLED=published", "CLAUDE_CODE_SESSION_ID=local_linux_exchange", endpoint)
			if text := p.wait(); !strings.Contains(text, chatpresence.Connecting) {
				t.Fatal("unexpected first answer", text)
			}
			staging := filepath.Join(root, "staging", "0123456789abcdef")
			if err := os.MkdirAll(staging, 0o755); err != nil {
				t.Fatal(err)
			}
			copyHelperImage(t, filepath.Join(staging, "oa-claude-integration"), 0)
			if err := os.Chmod(filepath.Join(staging, "oa-claude-integration"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := programfiles.ExchangeFolder(staging, published); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(staging); err != nil {
				t.Fatal(err)
			}
			if text := p.wait(); !strings.Contains(text, chatpresence.Connecting) {
				t.Fatal("the published helper did not answer after the exchange", text)
			}
			p.rows(2)
		})
	}
}

//go:build oa_identitytest && windows

package plug

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/runtime/packaged"
)

// In a plug built with oa_identitytest, OA_IDENTITYTEST_AGENT_PROGRAMS names
// one folder and OA_IDENTITYTEST_AGENT_PUBLISHER a publisher: a held program
// under that folder reports that publisher. A test that starts such a plug
// with a stand-in agent program sets both. While the file
// OA_IDENTITYTEST_AGENT_PUBLISHER_FILE names exists, its content is the
// publisher instead, read at each check.
func init() {
	dir := os.Getenv("OA_IDENTITYTEST_AGENT_PROGRAMS")
	publisher := os.Getenv("OA_IDENTITYTEST_AGENT_PUBLISHER")
	if !filepath.IsAbs(dir) || publisher == "" {
		return
	}
	override := os.Getenv("OA_IDENTITYTEST_AGENT_PUBLISHER_FILE")
	root := strings.ToLower(filepath.Clean(dir)) + string(filepath.Separator)
	// The stand-in machine has no agent package registered: DeclaredProgram
	// looks on PATH alone, and the person's own installed program is never
	// found.
	packageRegistrations = func(context.Context, string) ([]packaged.Registration, error) { return nil, nil }
	saved := verifyHeldPublisher
	verifyHeldPublisher = func(file *os.File) (string, error) {
		if !strings.HasPrefix(strings.ToLower(filepath.Clean(file.Name())), root) {
			return saved(file)
		}
		if filepath.IsAbs(override) {
			if raw, err := os.ReadFile(override); err == nil {
				return strings.TrimSpace(string(raw)), nil
			}
		}
		return publisher, nil
	}
}

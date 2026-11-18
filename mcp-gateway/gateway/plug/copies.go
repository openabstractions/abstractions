package plug

import (
	"os"
	"path/filepath"

	download "github.com/openabstractions/abstraction-download/go"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// IntegrationsFolder is the per-machine folder of installed integrations
// (integrations.MachineFolder).
func IntegrationsFolder() string { return integrations.MachineFolder() }

// UserIntegrationsFolder is the person's own folder of installed
// integrations (integrations.AccountFolder).
func UserIntegrationsFolder() string { return integrations.AccountFolder() }

// IntegrationRoots are the machine and the account integrations roots; tests
// replace them.
var IntegrationRoots = func() []string {
	return []string{IntegrationsFolder(), UserIntegrationsFolder()}
}

// copyRootOf is the integrations root program lies two levels under, as
// <root>\<helper folder>\<file>, or "".
func copyRootOf(program string) string {
	if program == "" || !filepath.IsAbs(program) {
		return ""
	}
	parent := filepath.Dir(filepath.Dir(filepath.Clean(program)))
	for _, root := range IntegrationRoots() {
		if root != "" && download.SamePath(root, parent) {
			return root
		}
	}
	return ""
}

// AnotherCopy reports whether a settings entry's command names another copy
// of the plug's program that is still in place: a different file with the
// plug's file name in the same helper folder of the machine or the account
// integrations root, such as the per-user copy beside a per-machine one.
// The removal of one copy leaves the app's connection to the other alone.
func AnotherCopy(command, plugFile string) bool {
	if command == "" || plugFile == "" || SameProgram(command, plugFile) ||
		!identity.SamePathName(filepath.Base(command), filepath.Base(plugFile)) ||
		!identity.SamePathName(filepath.Base(filepath.Dir(command)), filepath.Base(filepath.Dir(plugFile))) ||
		copyRootOf(command) == "" {
		return false
	}
	info, err := os.Stat(command)
	return err == nil && info.Mode().IsRegular()
}

// OtherCopy is the plug's program in the other integrations root, when the
// plug lies in one of them and that copy is in place, or "".
func OtherCopy(plugFile string) string {
	own := copyRootOf(plugFile)
	if own == "" {
		return ""
	}
	rel := filepath.Join(filepath.Base(filepath.Dir(plugFile)), filepath.Base(plugFile))
	for _, root := range IntegrationRoots() {
		if root == "" || download.SamePath(root, own) {
			continue
		}
		other := filepath.Join(root, rel)
		if info, err := os.Stat(other); err == nil && info.Mode().IsRegular() {
			return other
		}
	}
	return ""
}

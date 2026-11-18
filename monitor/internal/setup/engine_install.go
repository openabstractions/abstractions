package setup

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// testEngineInstalls holds the install declarations this package's tests add
// for fixture packages, by install identity. The release has none.
var testEngineInstalls = map[string]product.EngineInstall{}

// engineInstall is the install declaration of a's package, read by its
// install identity from the Setup engine declarations
// (product.SetupEngineInstall). A package without one installs as Setup's
// default portable archive and needs no engine feature.
func engineInstall(a Artifact) (product.EngineInstall, bool) {
	if declared, ok := testEngineInstalls[a.InstallIdentity]; ok {
		return declared, true
	}
	return product.SetupEngineInstall(a.InstallIdentity)
}

// declaredRoot is the install folder a declared Root names for version below
// data, or "" when the declaration names none.
func declaredRoot(data string, declared product.EngineInstall, version string) string {
	if declared.Root == "" {
		return ""
	}
	return filepath.Join(data, filepath.FromSlash(strings.ReplaceAll(declared.Root, "{version}", version)))
}

// checkFolderRule applies the declaration's closed folder rule to an install
// folder.
func checkFolderRule(declared product.EngineInstall, destination string) error {
	switch declared.FolderRule {
	case "":
		return nil
	case "short-batch-folder":
		return shortBatchFolder(filepath.Join(destination, "e"))
	}
	return fmt.Errorf("the package declares the unknown install folder rule %q", declared.FolderRule)
}

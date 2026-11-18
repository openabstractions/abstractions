//go:build oa_identitytest && windows

package main

import (
	"os"
	"path/filepath"

	identity "github.com/openabstractions/abstraction-identity"
)

// In a runtime built with oa_identitytest, OA_IDENTITYTEST_INSTALL_FOLDER
// names the folder that counts as OpenAbstractions' per-machine install
// folder. The main package sets it last, after the storage layout's own.
func init() {
	if dir := os.Getenv("OA_IDENTITYTEST_INSTALL_FOLDER"); filepath.IsAbs(dir) {
		identity.SetInstallFolderSource(func() string { return dir })
	}
}

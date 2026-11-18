//go:build !windows

package product

import (
	"path/filepath"

	"github.com/openabstractions/abstraction-facade/go/programfiles"
)

// rootInstallFolders is the running program's folder when only root can
// change it (programfiles.RootOnly), and none otherwise.
func rootInstallFolders() []string {
	exe, err := executable()
	if err != nil || !filepath.IsAbs(exe) {
		return nil
	}
	dir := filepath.Dir(filepath.Clean(exe))
	if !programfiles.RootOnly(dir) {
		return nil
	}
	return []string{dir}
}

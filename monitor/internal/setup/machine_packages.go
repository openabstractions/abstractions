package setup

import (
	"os"
	"path/filepath"

	identity "github.com/openabstractions/abstraction-identity"
)

// machinePackagesFolder is the packages folder of OpenAbstractions'
// per-machine install folder, which only administrators write. The one
// elevated install of an update pass (InstallStagedMachinePackages) copies
// each checked package there and installs it from there. The core carries
// no package: an account's pass finds a package beside Setup or downloads
// it. "" without a machine install.
var machinePackagesFolder = func() string {
	install := identity.InstallFolder()
	if install == "" || !filepath.IsAbs(install) {
		return ""
	}
	return filepath.Join(install, "packages")
}

// machinePackage is the packages-folder file of the catalog's package name
// with the pinned size, or "" when the folder or the file is missing. The
// name comes from the installed package list; the folder is never listed.
func machinePackage(name string, bytes int64) string {
	folder := machinePackagesFolder()
	if folder == "" || name == "" || filepath.Base(name) != name || !extensionFile.MatchString(name) {
		return ""
	}
	path := filepath.Join(folder, name)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != bytes {
		return ""
	}
	return path
}

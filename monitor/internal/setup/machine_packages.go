package setup

import (
	"os"
	"path/filepath"

	identity "github.com/openabstractions/abstraction-identity"
)

// machinePackagesFolder is the packages folder of OpenAbstractions'
// per-machine install folder, where Setup's elevated run placed the
// integration packages of its build; "" without a machine install.
var machinePackagesFolder = func() string {
	install := identity.InstallFolder()
	if install == "" || !filepath.IsAbs(install) {
		return ""
	}
	return filepath.Join(install, "packages")
}

// machinePackage is the packages-folder file of the catalog's package name
// with the pinned size, or "" when the folder does not hold it. The name
// comes from the compiled catalog; the folder is never listed.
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

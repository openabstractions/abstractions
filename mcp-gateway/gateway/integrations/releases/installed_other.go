//go:build !windows

package releases

// Installed answers none installed until the integration packages of this
// system exist.
func Installed(string) (version, title string, ok bool, err error) { return "", "", false, nil }

// PerUser reports no per-user package on this system.
func PerUser(string) (bool, error) { return false, nil }

// InstalledProduct answers no product code on this system.
func InstalledProduct(string) (string, error) { return "", nil }

// InstalledPackageFile answers no package on this system.
func InstalledPackageFile(string) (string, error) { return "", nil }

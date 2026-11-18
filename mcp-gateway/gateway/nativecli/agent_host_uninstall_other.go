//go:build !windows

package nativecli

// hostUninstallEntry finds nothing outside Windows, which alone keeps
// uninstall entries.
var hostUninstallEntry = func(string) bool { return false }

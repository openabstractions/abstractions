//go:build !windows && !darwin

package main

// desktopShell reports the program that starts what the person opens from
// the desktop: the first process on Linux.
func desktopShell(path string) bool {
	return path == "/sbin/init" || path == "/usr/lib/systemd/systemd" || path == "/lib/systemd/systemd"
}

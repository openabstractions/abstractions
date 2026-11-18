package main

// desktopShell reports the program that starts what the person opens from
// the desktop: the first process on macOS.
func desktopShell(path string) bool { return path == "/sbin/launchd" }

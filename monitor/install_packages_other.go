//go:build !windows

package main

// runInstallPackages refuses: machine packages install on Windows only.
func runInstallPackages(string) int { return 2 }

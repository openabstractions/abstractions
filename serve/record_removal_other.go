//go:build !windows

package main

// lockInUse is false off Windows: an open file can be unlinked or renamed there.
func lockInUse(error) bool { return false }

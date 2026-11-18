//go:build !darwin

package main

// awaitChildExit has nothing to do outside macOS: only a runtime on Mach
// services keeps handoff entries bound to a child's pid.
func awaitChildExit(int) {}

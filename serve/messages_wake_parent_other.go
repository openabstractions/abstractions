//go:build !windows

package main

// processStartedBySystem is false here, where no launcher chain is read.
func processStartedBySystem(int) bool { return false }

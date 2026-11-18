//go:build !windows && !linux && !darwin

package main

import "testing"

// imageIsOurs has nothing to replace here: only Windows, macOS and Linux images
// carry a signature the runtime reads.
func imageIsOurs(*testing.T, bool) {}

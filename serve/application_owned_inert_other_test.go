//go:build !linux

package main

import "testing"

// inertNativeImage is empty: only a Linux start checks the held file.
func inertNativeImage(*testing.T, string) ownedApplicationNativeImage {
	return ownedApplicationNativeImage{}
}

//go:build !linux

package main

import "github.com/openabstractions/abstractions/serve/internal/oasetup"

import "testing"

// inertNativeImage is empty: only a Linux start checks the held file.
func inertNativeImage(*testing.T, string) oasetup.OwnedApplicationNativeImage {
	return oasetup.OwnedApplicationNativeImage{}
}

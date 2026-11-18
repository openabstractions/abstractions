//go:build windows || darwin

package main

import (
	"os"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// imageIsOurs makes the observed image's own standing (registryImageOurs)
// answer ours for every image, as the runtime does for a program of its own
// signer.
func imageIsOurs(t *testing.T, ours bool) {
	t.Helper()
	saved := registryImageOurs
	t.Cleanup(func() { registryImageOurs = saved })
	registryImageOurs = func(*os.File, identity.Code, identity.Proof) bool { return ours }
}

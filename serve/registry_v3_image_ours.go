//go:build windows || darwin

package main

import (
	"os"

	identity "github.com/openabstractions/abstraction-identity"
)

// registryImageOurs is the observed image's own standing: bound, trusted
// and signed by the running OpenAbstractions' signer, read from the held
// file. A test replaces it.
var registryImageOurs = func(f *os.File, code identity.Code, proof identity.Proof) bool {
	return proof == identity.ProofBound && code.Trusted && standingSameSignerHeld(f)
}

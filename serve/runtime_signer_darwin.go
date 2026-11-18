package main

import (
	"fmt"
	"sync"

	identity "github.com/openabstractions/abstraction-identity"
)

// runtimeSelfSigner reads the runtime's own Team ID and signing identifier
// once, through SecCodeCopySelf.
var runtimeSelfSigner = sync.OnceValues(func() (codeSigner, error) {
	team, identifier, err := identity.SelfSigner()
	return codeSigner{team: team, identifier: identifier}, err
})

// runtimeOwnSigner is the runtime's own Developer ID Application signer, or
// the zero codeSigner when the runtime carries none or it cannot be read.
func runtimeOwnSigner(report func(error)) codeSigner {
	signer, err := runtimeSelfSigner()
	if err != nil {
		report(fmt.Errorf("runtime signature: %w", err))
		return codeSigner{}
	}
	return signer
}

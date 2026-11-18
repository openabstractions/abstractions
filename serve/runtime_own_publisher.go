package main

import (
	"os"

	"github.com/openabstractions/abstraction-facade/go-core/ownpublisher"
	identity "github.com/openabstractions/abstraction-identity"
)

// ownRuntimePublisher is rights' OwnPublisher host function: the publisher
// of this runtime's own image when that image is OA's (ownpublisher.Signed),
// and none otherwise. A runtime signed by anyone else, or unsigned, names no
// publisher as OA's.
func ownRuntimePublisher() (identity.Publisher, bool) {
	program, err := os.Executable()
	if err != nil {
		return identity.Publisher{}, false
	}
	code, proof, err := identity.VerifyFile(program, nil)
	if err != nil || !ownpublisher.Signed(identity.ImageEvidence{Program: program, Code: code, Proof: proof}) {
		return identity.Publisher{}, false
	}
	return identity.PublisherOfCode(code, proof)
}

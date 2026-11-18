package main

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"

	identity "github.com/openabstractions/abstraction-identity"
)

// An unsigned program is one Windows cannot attribute to a publisher: its
// image carries no signature, or a signature Windows refuses. Its Register
// pins the SHA-256 and size of the image the platform proved for the
// registering connection, and the entry is registered at once. A new image at the same path re-pins the name at
// its next Register; until then OpenAbstractions starts only the pinned
// image.

// errApplicationV3ImageChanged is an unsigned registration whose current image
// differs from the one it registered with, and which rights does not let
// stand at its path.
var errApplicationV3ImageChanged = errors.New("applications@3: unsigned program changed since it registered")

// applicationImageUnsigned reports a verdict that names no trusted publisher:
// no signature, or a signature Windows refused.
func applicationImageUnsigned(code identity.Code, proof identity.Proof) bool {
	return !code.Trusted && (proof == identity.ProofUnsigned || proof == identity.ProofInvalid)
}

// heldSigned reports a trusted signature bound to a held image.
func heldSigned(h *heldApplicationManifest) bool {
	return h != nil && h.Code.Trusted && h.Proof == identity.ProofBound
}

func applicationImageDigest(v string) bool {
	raw, err := hex.DecodeString(v)
	return err == nil && len(raw) == 32 && strings.ToLower(v) == v
}

// heldPin is the held image's SHA-256 and size.
func (d *applicationDirectory) heldPin(ctx context.Context, h *heldApplicationManifest) (string, int64, error) {
	if d.imagePin != nil {
		return d.imagePin(ctx, h)
	}
	return applicationHeldPin(ctx, h)
}

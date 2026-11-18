package oasetup

import (
	identity "github.com/openabstractions/abstraction-identity"
)

// ApplicationImageUnsigned reports a verdict that names no trusted publisher:
// no signature, or a signature Windows refused.
func ApplicationImageUnsigned(code identity.Code, proof identity.Proof) bool {
	return !code.Trusted && (proof == identity.ProofUnsigned || proof == identity.ProofInvalid)
}

// PublisherVerdict is the verdict a held image counts with: a trusted
// signature that names no maker (a catalog signature, a root only the
// account trusts, a development key no longer listed) counts as no
// signature, and the image is one exact file kept by its pin. A maker's
// signature without product fields stays signed.
func PublisherVerdict(code identity.Code, proof identity.Proof) (identity.Code, identity.Proof) {
	if code.Trusted && proof == identity.ProofBound {
		if _, ok := identity.MakerOfCode(code, proof); !ok {
			code.Trusted = false
			return code, identity.ProofInvalid
		}
	}
	return code, proof
}

// HeldSigned reports a trusted signature bound to a held image.
func HeldSigned(h *HeldApplicationManifest) bool {
	return h != nil && h.Code.Trusted && h.Proof == identity.ProofBound
}

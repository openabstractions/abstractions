package oasetup

import (
	"slices"

	identity "github.com/openabstractions/abstraction-identity"
)

// OaReleaseSigners are OpenAbstractions' own release signers: the P-06
// publisher key and the issuer key of each certificate a release was signed
// with. A developer machine's runtime trusts a per-account app package that
// carries one of these pairs. The release lane checks the newest pair against
// the signing certificate and refuses the cut when either key differs.
//
// To compute a pair again, run identity.VerifyHeldFileSigner on a file the
// release signed, on a machine whose root store holds the certificate's root:
// Publisher is "authenticode-dn-sha256:" and the SHA-256 of the leaf's DER
// subject; Issuer is "authenticode-issuer-dn-sha256:" and the SHA-256 of the
// leaf's DER issuer name.
//
// A renewed certificate whose subject and issuer are unchanged keeps the
// same pair. A changed subject or issuing CA gives a new pair: a release
// adds it here and keeps the earlier ones, so packages signed before stay
// trusted.
//
// The newest pair is listed last: release/signer_pair.py checks the cut's
// signing certificate against the last entry.
var OaReleaseSigners = []identity.SignerKeys{
	// Certum "Open Source Developer Reinis Lusis", Certum Code Signing 2021 CA,
	// valid from October 2026 to October 2027 (installer/certum_simplysign.json).
	// Computed from the published OpenAbstractions-Setup-0.9.0.exe by
	// release/signer_pair.py and by identity.VerifyHeldFileSigner.
	{Publisher: "authenticode-dn-sha256:a03e10c0e186dc7a3aa5893863002fb4ef253a1631fe050cb08cc2375efe60dd", Issuer: "authenticode-issuer-dn-sha256:db7655ce36140a4a9755d209c5d0179cb96283e068486a1a1db4ea500ec2d75d"},
}

// oaReleaseSigner reports whether keys are one of OpenAbstractions' own
// release signers. Both keys must match; a display name is never compared.
func oaReleaseSigner(keys identity.SignerKeys) bool {
	return keys.Publisher != "" && keys.Issuer != "" && slices.Contains(OaReleaseSigners, keys)
}

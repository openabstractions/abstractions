package oasetup

import identity "github.com/openabstractions/abstraction-identity"

// VerdictNotRead reports a verdict Windows could not finish: the signer's
// revocation could not be checked, or its chain could not be built.
func VerdictNotRead(code identity.Code) bool {
	return code.Status == identity.StatusRevocationUnknown || code.Status == "signed, but the certificate chain could not be built"
}

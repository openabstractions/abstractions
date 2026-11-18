package product

import (
	"os"

	identity "github.com/openabstractions/abstraction-identity"
)

// verifiedSigner is the signer of a file's code signature.
func verifiedSigner(program string) publisher { return heldPathSigner(program) }

// verifiedHeldSigner reads the code signature of a held file: the
// Apple-anchored Developer ID team, or the key id of a listed development
// certificate.
func verifiedHeldSigner(f *os.File) publisher {
	code, _, err := identity.VerifyHeldFile(f, nil)
	if err != nil || !code.Trusted {
		return publisher{}
	}
	return codeSigner(code)
}

// runningProgramSigner reads the running code's own signature: its
// Developer ID team, or the listed development certificate it carries. An
// ad hoc build has none.
func runningProgramSigner() publisher {
	if team, _, err := identity.SelfSigner(); err == nil && team != "" {
		return publisher{Key: "team:" + team}
	}
	if key, _, ok := identity.SelfDevKey(); ok {
		return publisher{Key: "dev-key:" + key.KeyID}
	}
	return publisher{}
}

func codeSigner(code identity.Code) publisher {
	switch {
	case code.TeamAnchored && code.TeamID != "":
		return publisher{Key: "team:" + code.TeamID}
	case code.DevKeyID != "":
		return publisher{Key: "dev-key:" + code.DevKeyID}
	}
	return publisher{}
}

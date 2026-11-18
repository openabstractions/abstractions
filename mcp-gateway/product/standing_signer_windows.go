package product

import (
	"os"

	identity "github.com/openabstractions/abstraction-identity"
)

// verifiedSigner is the publisher key of a file's trusted embedded
// signature.
func verifiedSigner(program string) publisher {
	code, _, key, err := identity.VerifyFilePublisher(program, nil)
	if err != nil || !code.Trusted {
		return publisher{}
	}
	return publisher{Key: key}
}

// verifiedHeldSigner is verifiedSigner for a held file.
func verifiedHeldSigner(f *os.File) publisher {
	code, _, key, err := identity.VerifyHeldFilePublisher(f, nil)
	if err != nil || !code.Trusted {
		return publisher{}
	}
	return publisher{Key: key}
}

// runningProgramSigner is the signer of the running program's file.
func runningProgramSigner() publisher {
	exe, err := executable()
	if err != nil {
		return publisher{}
	}
	return fileSigner(exe)
}

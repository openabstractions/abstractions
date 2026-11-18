package product

import (
	"os"

	identity "github.com/openabstractions/abstraction-identity"
)

// verifiedSigner is the signer of a file's detached signature.
func verifiedSigner(program string) publisher { return heldPathSigner(program) }

// verifiedHeldSigner reads the detached signature of a held file: the key id
// of a listed development certificate, or the release subject and issuer.
func verifiedHeldSigner(f *os.File) publisher {
	ensureReleaseSigner()
	code, _, err := identity.VerifyHeldFile(f, nil)
	if err != nil || !code.Trusted {
		return publisher{}
	}
	if code.DevKeyID != "" {
		return publisher{Key: "dev-key:" + code.DevKeyID}
	}
	if code.Subject == "" {
		return publisher{}
	}
	return publisher{Key: "release:" + code.Subject + "\x00" + code.Issuer}
}

// runningImage opens the file the running program runs from; a test
// replaces it.
var runningImage = func() (*os.File, error) { return os.Open("/proc/self/exe") }

// runningProgramSigner reads the detached signature of the file the running
// program runs from, held open, whatever its path names now.
func runningProgramSigner() publisher {
	f, err := runningImage()
	if err != nil {
		return publisher{}
	}
	defer f.Close()
	return heldSigner(f)
}

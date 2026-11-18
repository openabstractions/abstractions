package integrations

import (
	"bytes"
	"crypto/sha256"
	"io"
	"os"
	"path/filepath"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/trustedpath"
)

// SameSigner reports a program file the platform verifies with the running
// program's own signer. The product package sets it; unset, no file passes
// by its signer.
var SameSigner func(program string) bool

// ImageVouched reports a helper image that may read by its
// integration's product name, by the test the Panel applies: a file the
// platform verifies with the running program's own signer, a file in a
// folder only an administrator changes, or, on a machine in Developer Mode,
// a file with the same bytes as the helper its integration installed in the
// per-machine integrations folder.
func ImageVouched(program string) bool {
	if program == "" {
		return false
	}
	if SameSigner != nil && SameSigner(program) || machineOwned(program) {
		return true
	}
	if !identity.DeveloperModeOn() {
		return false
	}
	root := MachineFolder()
	if root == "" {
		return false
	}
	base := hostProgramStem(filepath.Base(program))
	installed := filepath.Join(root, base, hostProgramFile(base))
	return machineOwned(installed) && sameContent(program, installed)
}

func machineOwned(path string) bool {
	return trustedpath.CheckExecutable(path, trustedpath.MachineOwners()) == nil
}

func sameContent(a, b string) bool {
	da, ok := contentDigest(a)
	if !ok {
		return false
	}
	db, ok := contentDigest(b)
	return ok && bytes.Equal(da, db)
}

func contentDigest(path string) ([]byte, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, false
	}
	return h.Sum(nil), true
}

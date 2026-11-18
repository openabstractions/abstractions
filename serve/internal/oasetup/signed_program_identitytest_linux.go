//go:build oa_identitytest && linux

package oasetup

import (
	"crypto/x509/pkix"
	"os"
	"path/filepath"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// LinuxSignedProgram, for tests, writes a copy of /usr/bin/true under the home folder,
// signed by signer when signer is not nil, and is its path.
func LinuxSignedProgram(t *testing.T, signer *identity.IdentityTestSigner) string {
	t.Helper()
	home, err := layout.ProcessHome()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(home, "oa-beside-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	program := filepath.Join(dir, "acme-helper")
	image, err := os.ReadFile("/usr/bin/true")
	if err != nil {
		t.Fatal(err)
	}
	image = append(image, t.Name()...)
	if err := os.WriteFile(program, image, 0o700); err != nil {
		t.Fatal(err)
	}
	if signer != nil {
		WriteBeside(t, program, identity.DetachedSignatureSuffix, signer.Sign(t, image))
	}
	return program
}

func WriteBeside(t *testing.T, program, leaf string, data []byte) {
	t.Helper()
	if err := os.WriteFile(program+leaf, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// WriteSignedBeside writes a document beside program and, when signer is
// not nil, its detached signature.
func WriteSignedBeside(t *testing.T, program, leaf string, data []byte, signer *identity.IdentityTestSigner) {
	t.Helper()
	WriteBeside(t, program, leaf, data)
	if signer != nil {
		WriteBeside(t, program, leaf+identity.DetachedSignatureSuffix, signer.Sign(t, data))
	}
}

func ListedLinuxSigner(t *testing.T) identity.IdentityTestSigner {
	t.Helper()
	signer := identity.IdentityTestNewSigner(t, pkix.Name{CommonName: "OA Test Developer"}, nil, false)
	// The trust list folder resolves at its first use; resolving it first
	// keeps the list the test sets.
	identity.DevTrustFolder()
	identity.IdentityTestDevTrust(t, []identity.DevKey{signer.DevKey("acme")})
	return signer
}

// AsRuntime makes program the runtime's image for the test.
func AsRuntime(t *testing.T, program string) {
	t.Helper()
	savedName, savedFile := RuntimeImageName, runtimeRunningFile
	t.Cleanup(func() { RuntimeImageName, runtimeRunningFile = savedName, savedFile })
	RuntimeImageName = func() (string, error) { return program, nil }
	runtimeRunningFile = program
}

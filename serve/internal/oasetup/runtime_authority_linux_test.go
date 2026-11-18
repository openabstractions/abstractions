//go:build oa_identitytest

package oasetup

import (
	"crypto/x509"
	"crypto/x509/pkix"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

func trustsProgram(t *testing.T, authority RuntimeAuthority, program string) error {
	t.Helper()
	held, err := OpenHeldApplicationImage(t.Context(), fileid.Self, program)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	return authority.Trusts(t.Context(), held)
}

func holdAuthority(t *testing.T) RuntimeAuthority {
	t.Helper()
	runtime, authority, err := HoldRuntimeAuthority(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { runtime.Close() })
	return authority
}

// TestLinuxRuntimeAuthorityTrustsItsOwnCertificate: a runtime signed by a
// listed developer certificate trusts an image signed by that certificate
// and refuses one signed by another listed certificate. A release runtime
// trusts a release image and refuses a developer's. An unsigned runtime
// trusts no declaration. A runtime image that is not the running file is
// refused.
func TestLinuxRuntimeAuthorityTrustsItsOwnCertificate(t *testing.T) {
	identity.DevTrustFolder()
	mine := identity.IdentityTestNewSigner(t, pkix.Name{CommonName: "OA Test Developer"}, nil, false)
	other := identity.IdentityTestNewSigner(t, pkix.Name{CommonName: "OA Test Other Developer"}, nil, false)
	identity.IdentityTestDevTrust(t, []identity.DevKey{mine.DevKey("acme"), other.DevKey("other")})
	ca := identity.IdentityTestNewSigner(t, pkix.Name{CommonName: "OA Test Release CA"}, nil, true)
	releaseSigner := identity.IdentityTestNewSigner(t, pkix.Name{CommonName: "OpenAbstractions", Organization: []string{"OpenAbstractions"}}, &ca, false)
	identity.SetReleaseSigner([]*x509.Certificate{ca.Cert}, releaseSigner.Cert.RawSubject)
	t.Cleanup(func() { identity.SetReleaseSigner(nil, nil) })

	byMine, byOther := LinuxSignedProgram(t, &mine), LinuxSignedProgram(t, &other)
	byRelease, unsigned := LinuxSignedProgram(t, &releaseSigner), LinuxSignedProgram(t, nil)

	AsRuntime(t, LinuxSignedProgram(t, &mine))
	developer := holdAuthority(t)
	if err := trustsProgram(t, developer, byMine); err != nil {
		t.Fatalf("a developer's runtime refused an image signed by its certificate: %v", err)
	}
	for _, program := range []string{byOther, byRelease, unsigned} {
		if err := trustsProgram(t, developer, program); err == nil {
			t.Fatalf("a developer's runtime trusted %s", program)
		}
	}

	AsRuntime(t, LinuxSignedProgram(t, &releaseSigner))
	release := holdAuthority(t)
	if err := trustsProgram(t, release, byRelease); err != nil {
		t.Fatalf("a release runtime refused a release image: %v", err)
	}
	for _, program := range []string{byMine, unsigned} {
		if err := trustsProgram(t, release, program); err == nil {
			t.Fatalf("a release runtime trusted %s", program)
		}
	}

	AsRuntime(t, LinuxSignedProgram(t, nil))
	none := holdAuthority(t)
	if none.TrustsDeclarations() {
		t.Fatal("an unsigned runtime trusts declarations")
	}
	for _, program := range []string{byMine, byRelease} {
		if err := trustsProgram(t, none, program); err == nil {
			t.Fatalf("an unsigned runtime trusted %s", program)
		}
	}

	AsRuntime(t, byMine)
	runtimeRunningFile = byOther
	if runtime, _, err := HoldRuntimeAuthority(t.Context()); err == nil {
		runtime.Close()
		t.Fatal("a runtime image other than the running file was held")
	}
}

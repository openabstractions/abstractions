//go:build oa_identitytest

package main

import (
	"crypto/x509"
	"crypto/x509/pkix"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// asRuntime makes program the runtime's image for the test.
func asRuntime(t *testing.T, program string) {
	t.Helper()
	savedName, savedFile := runtimeImageName, runtimeRunningFile
	t.Cleanup(func() { runtimeImageName, runtimeRunningFile = savedName, savedFile })
	runtimeImageName = func() (string, error) { return program, nil }
	runtimeRunningFile = program
}

func trustsProgram(t *testing.T, authority runtimeAuthority, program string) error {
	t.Helper()
	held, err := openHeldApplicationImage(t.Context(), fileid.Self, program)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	return authority.trusts(t.Context(), held)
}

func holdAuthority(t *testing.T) runtimeAuthority {
	t.Helper()
	runtime, authority, err := holdRuntimeAuthority(t.Context())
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

	byMine, byOther := linuxSignedProgram(t, &mine), linuxSignedProgram(t, &other)
	byRelease, unsigned := linuxSignedProgram(t, &releaseSigner), linuxSignedProgram(t, nil)

	asRuntime(t, linuxSignedProgram(t, &mine))
	developer := holdAuthority(t)
	if err := trustsProgram(t, developer, byMine); err != nil {
		t.Fatalf("a developer's runtime refused an image signed by its certificate: %v", err)
	}
	for _, program := range []string{byOther, byRelease, unsigned} {
		if err := trustsProgram(t, developer, program); err == nil {
			t.Fatalf("a developer's runtime trusted %s", program)
		}
	}

	asRuntime(t, linuxSignedProgram(t, &releaseSigner))
	release := holdAuthority(t)
	if err := trustsProgram(t, release, byRelease); err != nil {
		t.Fatalf("a release runtime refused a release image: %v", err)
	}
	for _, program := range []string{byMine, unsigned} {
		if err := trustsProgram(t, release, program); err == nil {
			t.Fatalf("a release runtime trusted %s", program)
		}
	}

	asRuntime(t, linuxSignedProgram(t, nil))
	none := holdAuthority(t)
	if none.trustsDeclarations() {
		t.Fatal("an unsigned runtime trusts declarations")
	}
	for _, program := range []string{byMine, byRelease} {
		if err := trustsProgram(t, none, program); err == nil {
			t.Fatalf("an unsigned runtime trusted %s", program)
		}
	}

	asRuntime(t, byMine)
	runtimeRunningFile = byOther
	if runtime, _, err := holdRuntimeAuthority(t.Context()); err == nil {
		runtime.Close()
		t.Fatal("a runtime image other than the running file was held")
	}
}

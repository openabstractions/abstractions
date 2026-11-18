//go:build oa_identitytest && linux

package product

import (
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// packageProgram writes a provider program and, when sig is not nil, its
// detached signature into a package root under the person's home folder.
func packageProgram(t *testing.T, data, sig []byte) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(home, "oa-product-signed-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	program := filepath.Join(dir, "engines", "llamacpp", "llamacpp-provider")
	if err := os.MkdirAll(filepath.Dir(program), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, data, 0o700); err != nil {
		t.Fatal(err)
	}
	if sig != nil {
		if err := os.WriteFile(program+identity.DetachedSignatureSuffix, sig, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return program
}

func TestLinuxPackageProgramSignedByReleaseOrListedDeveloper(t *testing.T) {
	saved := releaseAnchor
	releaseAnchor = nil
	t.Cleanup(func() { releaseAnchor = saved })
	subject := pkix.Name{Organization: []string{"OpenAbstractions Test"}, CommonName: "OpenAbstractions Test"}
	raw, err := asn1.Marshal(subject.ToRDNSequence())
	if err != nil {
		t.Fatal(err)
	}
	ca := identity.IdentityTestNewSigner(t, pkix.Name{CommonName: "OA Test Release CA"}, nil, true)
	identity.SetReleaseSigner([]*x509.Certificate{ca.Cert}, raw)
	t.Cleanup(func() { identity.SetReleaseSigner(nil, nil) })
	identity.IdentityTestDevTrust(t, nil)

	data := []byte("\x7fELF provider build 1")
	release := identity.IdentityTestNewSigner(t, subject, &ca, false)
	if ok, why := SignedVerdict(packageProgram(t, data, release.Sign(t, data))); !ok {
		t.Fatalf("a release-signed program has no standing: %s", why)
	}

	changed := packageProgram(t, append([]byte(nil), data...), release.Sign(t, data))
	if err := os.WriteFile(changed, []byte("\x7fELF provider build 2"), 0o700); err != nil {
		t.Fatal(err)
	}
	otherCA := identity.IdentityTestNewSigner(t, pkix.Name{CommonName: "Another CA"}, nil, true)
	otherSubject := identity.IdentityTestNewSigner(t, pkix.Name{Organization: []string{"Someone Else"}, CommonName: "Someone Else"}, &ca, false)
	for name, program := range map[string]string{
		"one changed byte":     changed,
		"no signature":         packageProgram(t, data, nil),
		"another CA":           packageProgram(t, data, identity.IdentityTestNewSigner(t, subject, &otherCA, false).Sign(t, data)),
		"another subject":      packageProgram(t, data, otherSubject.Sign(t, data)),
		"self-signed, same CN": packageProgram(t, data, identity.IdentityTestNewSigner(t, subject, nil, false).Sign(t, data)),
	} {
		if ok, why := SignedVerdict(program); ok || why == "" {
			t.Errorf("%s: standing %v, reason %q", name, ok, why)
		}
	}

	developer := identity.IdentityTestNewSigner(t, pkix.Name{CommonName: "A developer"}, nil, false)
	signed := packageProgram(t, data, developer.Sign(t, data))
	if Signed(signed) {
		t.Fatal("an unlisted developer certificate gives standing")
	}
	sum := sha256.Sum256(developer.Cert.Raw)
	identity.IdentityTestDevTrust(t, []identity.DevKey{{KeyID: hex.EncodeToString(sum[:]), Platform: "linux",
		PublicKey: developer.Cert.Raw, Publisher: "a-developer"}})
	if ok, why := SignedVerdict(packageProgram(t, data, developer.Sign(t, data))); !ok {
		t.Fatalf("a listed developer certificate gives no standing: %s", why)
	}
}

// A package signed with a listed certificate other than the runtime's waits
// for Keep: kin is the runtime's own signer, and a release runtime has no
// developer kin.
func TestLinuxPackageOfAnotherListedCertificateWaits(t *testing.T) {
	saved, savedImage := releaseAnchor, runningImage
	releaseAnchor = nil
	reset := func() {
		signerMu.Lock()
		runningSigner = nil
		clear(fileSigners)
		signerMu.Unlock()
	}
	t.Cleanup(func() { releaseAnchor, runningImage = saved, savedImage; reset() })
	subject := pkix.Name{Organization: []string{"OpenAbstractions Test"}, CommonName: "OpenAbstractions Test"}
	raw, err := asn1.Marshal(subject.ToRDNSequence())
	if err != nil {
		t.Fatal(err)
	}
	ca := identity.IdentityTestNewSigner(t, pkix.Name{CommonName: "OA Test Release CA"}, nil, true)
	identity.SetReleaseSigner([]*x509.Certificate{ca.Cert}, raw)
	t.Cleanup(func() { identity.SetReleaseSigner(nil, nil) })
	release := identity.IdentityTestNewSigner(t, subject, &ca, false)
	mine := identity.IdentityTestNewSigner(t, pkix.Name{CommonName: "The runtime's developer"}, nil, false)
	other := identity.IdentityTestNewSigner(t, pkix.Name{CommonName: "Another developer"}, nil, false)
	var keys []identity.DevKey
	for name, s := range map[string]identity.IdentityTestSigner{"mine": mine, "other": other} {
		sum := sha256.Sum256(s.Cert.Raw)
		keys = append(keys, identity.DevKey{KeyID: hex.EncodeToString(sum[:]), Platform: "linux", PublicKey: s.Cert.Raw, Publisher: name})
	}
	identity.IdentityTestDevTrust(t, keys)

	runtimeData, data := []byte("\x7fELF runtime"), []byte("\x7fELF provider")
	devRuntime := packageProgram(t, runtimeData, mine.Sign(t, runtimeData))
	runningImage = func() (*os.File, error) { return os.Open(devRuntime) }
	reset()
	if !SameSigner(packageProgram(t, data, mine.Sign(t, data))) {
		t.Fatal("a package of the runtime's own listed certificate is not kin")
	}
	if SameSigner(packageProgram(t, data, other.Sign(t, data))) {
		t.Fatal("a package of another listed certificate is kin")
	}
	if SameSigner(packageProgram(t, data, release.Sign(t, data))) {
		t.Fatal("a release package is kin of a development runtime")
	}
	releaseRuntime := packageProgram(t, runtimeData, release.Sign(t, runtimeData))
	runningImage = func() (*os.File, error) { return os.Open(releaseRuntime) }
	reset()
	if !SameSigner(packageProgram(t, data, release.Sign(t, data))) {
		t.Fatal("a release package is not kin of the release runtime")
	}
	if SameSigner(packageProgram(t, data, mine.Sign(t, data))) {
		t.Fatal("a listed developer package is kin of the release runtime")
	}
}

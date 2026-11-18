//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// continuityPublisher is a trusted Authenticode signer for the test seam
// verifyRegistryHeldImage; the repository has no trusted test signer.
var continuityPublisher = identity.Code{Trusted: true, Status: "valid", Subject: "CN=OA Test Publisher, O=OA Test, C=LV",
	Issuer: "CN=OA Test CA", Organization: "OA Test", CommonName: "OA Test Publisher", Country: "LV"}

type engineContinuityFixture struct {
	p       *runtimeProviders
	d       *applicationDirectory
	program string
	key     string
	image   struct {
		code  identity.Code
		proof identity.Proof
	}
}

// newEngineContinuityFixture registers lemonaded.exe from an installation
// declaration in a tools folder inside the running test binary's folder, with
// a roster that lacks lemonaded.exe. The runtime and the first image read as
// signed by continuityPublisher; the first image reads as first.
func newEngineContinuityFixture(t *testing.T, first identity.Code) *engineContinuityFixture {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	tools, err := os.MkdirTemp(filepath.Dir(self), "oa-engine-continuity-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tools) })
	f := &engineContinuityFixture{program: filepath.Join(tools, "lemonaded.exe")}
	if err := os.WriteFile(f.program, data, 0o700); err != nil {
		t.Fatal(err)
	}
	f.image.code, f.image.proof = first, identity.ProofBound
	savedVerify, savedRoster := verifyRegistryHeldImage, shippedProviderImages
	savedProtected, savedUser, savedSigner := standingInstallFolders, standingUserInstallFolder, standingSameSigner
	t.Cleanup(func() {
		verifyRegistryHeldImage, shippedProviderImages = savedVerify, savedRoster
		standingInstallFolders, standingUserInstallFolder, standingSameSigner = savedProtected, savedUser, savedSigner
	})
	verifyRegistryHeldImage = func(file *os.File, _ *identity.Options) (identity.Code, identity.Proof, error) {
		if filepath.Base(file.Name()) == "lemonaded.exe" {
			return f.image.code, f.image.proof, nil
		}
		return continuityPublisher, identity.ProofBound, nil
	}
	other := sha256.Sum256([]byte("another engine"))
	shippedProviderImages = shippedTestRecord(map[string]string{"modelhostd.exe": hex.EncodeToString(other[:])})
	standingInstallFolders = func() []string { return nil }
	standingUserInstallFolder = func() string { return "" }
	standingSameSigner = func(program string) bool { return identity.SameSubjectProgram(program, f.program) }

	f.p, f.d, _ = registry3LegacyFixture(t)
	options, _ := isolatedRuntime(t)
	f.p.endpointFor = options.endpointFor
	f.p.installation = filepath.Join(tools, installationDeclarationsDir)
	if err := os.Mkdir(f.p.installation, 0o700); err != nil {
		t.Fatal(err)
	}
	registry3WriteLegacy(t, f.p.installation, registry3LegacyFile(product.Lemonade, f.program))
	if err := f.p.adoptProgramRegistrations(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, _, _, _, _, err := f.d.programRegistrations(t.Context())
	if err != nil || len(rows) != 1 || rows[0].State != registration.StateEnabled || rows[0].Verification != registration.VerificationVerified {
		t.Fatal("installed engine did not register with product standing", rows, err)
	}
	f.key = rows[0].Key
	return f
}

// replace puts another build at the program's path, as the engine MSI does.
func (f *engineContinuityFixture) replace(t *testing.T, code identity.Code, proof identity.Proof) string {
	t.Helper()
	data, err := os.ReadFile(f.program)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.program, f.program+".previous"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.program, append(data, 1), 0o700); err != nil {
		t.Fatal(err)
	}
	f.image.code, f.image.proof = code, proof
	key, err := fileid.FileKey(f.program)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// restart reads the same Registry state and declarations with a new
// directory and provider owner, as the next runtime start does.
func (f *engineContinuityFixture) restart(t *testing.T) {
	t.Helper()
	d := registration1459Directory(t, filepath.Dir(f.d.dir))
	p := &runtimeProviders{dir: f.p.dir, installation: f.p.installation, disabledPath: f.p.disabledPath, report: func(err error) { t.Log(err) }, supervisors: map[string]*providerSupervisor{}, retiring: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	p.registrationDirectory = func() *applicationDirectory { return d }
	p.endpointFor = f.p.endpointFor
	f.p, f.d = p, d
	if err := p.adoptProgramRegistrations(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func (f *engineContinuityFixture) row(t *testing.T) registration.Registration {
	t.Helper()
	row, found := programRegistrationNow(f.d, f.key)
	if !found {
		t.Fatal("registration lost")
	}
	return row
}

func (f *engineContinuityFixture) rebound(t *testing.T, want string) {
	t.Helper()
	row := f.row(t)
	if row.State != registration.StateEnabled || row.Verification != registration.VerificationVerified || f.d.v3.programSources[f.key].FileKey != want {
		t.Fatal("same-signer engine image did not rebind", row.State, row.Verification, row.VerificationReason, f.d.v3.programSources[f.key])
	}
	if marks := f.d.programSelfEntries(); len(marks) != 0 {
		t.Fatal("the rebind asked a question", marks)
	}
}

func TestEngineImageContinuityStartupRecheck(t *testing.T) {
	f := newEngineContinuityFixture(t, continuityPublisher)
	key := f.replace(t, continuityPublisher, identity.ProofBound)
	f.restart(t)
	f.rebound(t, key)
}

// A prior record 0.8.1 wrote carries only Subject, Issuer and Trusted.
func TestEngineImageContinuityStartupRecheckFrom081Record(t *testing.T) {
	f := newEngineContinuityFixture(t, identity.Code{Trusted: true, Status: "valid", Subject: continuityPublisher.Subject, Issuer: continuityPublisher.Issuer})
	key := f.replace(t, continuityPublisher, identity.ProofBound)
	f.restart(t)
	f.rebound(t, key)
}

func TestEngineImageContinuityReturnedImage(t *testing.T) {
	f := newEngineContinuityFixture(t, continuityPublisher)
	key := f.replace(t, continuityPublisher, identity.ProofBound)
	var file providerFile
	for _, s := range f.p.sorted() {
		if s.file.RegistrationKey == f.key {
			file = s.file
		}
	}
	if file.RegistrationKey == "" {
		t.Fatal("running runtime supervises no engine")
	}
	f.p.reviewReturnedProviderImages(t.Context())
	f.rebound(t, key)
}

func TestEngineImageContinuityStillAsks(t *testing.T) {
	other := continuityPublisher
	other.Subject, other.CommonName, other.Organization = "CN=Someone Else, O=Else, C=LV", "Someone Else", "Else"
	for _, test := range []struct {
		name  string
		code  identity.Code
		proof identity.Proof
		setup func(t *testing.T, f *engineContinuityFixture)
	}{
		{name: "unsigned image", code: identity.Code{Status: "no signature"}, proof: identity.ProofUnsigned},
		{name: "different signer", code: other, proof: identity.ProofBound},
		{name: "roster digest mismatch", code: continuityPublisher, proof: identity.ProofBound, setup: func(t *testing.T, f *engineContinuityFixture) {
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			rel, err := filepath.Rel(filepath.Dir(self), f.program)
			if err != nil {
				t.Fatal(err)
			}
			wrong := sha256.Sum256([]byte("another build"))
			shippedProviderImages = shippedTestRecord(map[string]string{filepath.ToSlash(rel): hex.EncodeToString(wrong[:])})
		}},
		{name: "protected folder image writable by its user", code: continuityPublisher, proof: identity.ProofBound, setup: func(t *testing.T, f *engineContinuityFixture) {
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			standingInstallFolders = func() []string { return []string{filepath.Dir(self)} }
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newEngineContinuityFixture(t, continuityPublisher)
			if test.setup != nil {
				test.setup(t, f)
			}
			previous := f.d.v3.programSources[f.key].FileKey
			f.replace(t, test.code, test.proof)
			f.restart(t)
			if row := f.row(t); row.Verification != registration.VerificationChanged || f.d.v3.programSources[f.key].FileKey != previous {
				t.Fatal("a changed image rebound without a question", row.Verification, row.VerificationReason)
			}
		})
	}
}

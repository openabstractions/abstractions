//go:build windows

package main

import (
	"encoding/json"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"strings"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
)

// packageContinuityFixture is an engine package root in the installation's
// engines folder, which only administrators write, registered from its
// declaration. The runtime reads as signed by runtimeCode; the package's
// program reads as image.
type packageContinuityFixture struct {
	p       *runtimeProviders
	d       *applicationDirectory
	program string
	image   struct {
		code  identity.Code
		proof identity.Proof
	}
}

var otherMaker = identity.Code{Trusted: true, Status: "valid", Subject: "CN=Acme Engines, O=Acme, C=LV", Issuer: continuityPublisher.Issuer,
	Organization: "Acme", CommonName: "Acme Engines", Country: "LV"}

func newPackageContinuityFixture(t *testing.T, runtimeCode, first identity.Code, firstProof identity.Proof, protected bool) *packageContinuityFixture {
	return newPackageContinuityFixtureChecked(t, runtimeCode, first, firstProof, protected, protected)
}

// newPackageContinuityFixtureChecked is newPackageContinuityFixture where
// adminOnly says whether the package's program passes the
// administrator-only check.
func newPackageContinuityFixtureChecked(t *testing.T, runtimeCode, first identity.Code, firstProof identity.Proof, protected, adminOnly bool) *packageContinuityFixture {
	t.Helper()
	self := testProgram(t)
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	tools, err := os.MkdirTemp(filepath.Dir(self), "oa-package-continuity-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tools) })
	root := filepath.Join(tools, enginePackagesDir, "acme")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	f := &packageContinuityFixture{program: filepath.Join(root, "acme-provider.exe")}
	if err := os.WriteFile(f.program, data, 0o700); err != nil {
		t.Fatal(err)
	}
	f.image.code, f.image.proof = first, firstProof
	savedVerify, savedProtected, savedUser, savedImage, savedOwned, savedCheck := verifyRegistryHeldImage, standingInstallFolders, standingUserInstallFolder, standingPackageImage, oasetup.HeldImageMachineOwned, integrationMachineCheck
	t.Cleanup(func() {
		verifyRegistryHeldImage, standingInstallFolders, standingUserInstallFolder, standingPackageImage, oasetup.HeldImageMachineOwned, integrationMachineCheck = savedVerify, savedProtected, savedUser, savedImage, savedOwned, savedCheck
	})
	integrationMachineCheck = func(program string) error {
		if adminOnly && identity.SamePathName(program, f.program) {
			return nil
		}
		return os.ErrPermission
	}
	verifyRegistryHeldImage = func(file *os.File, _ *identity.Options) (identity.Code, identity.Proof, error) {
		if strings.EqualFold(filepath.Base(file.Name()), "acme-provider.exe") {
			return f.image.code, f.image.proof, nil
		}
		return runtimeCode, identity.ProofBound, nil
	}
	// The administrator-only stand-in: the engines folder is an install
	// folder, and its files pass the machine owner check.
	standingInstallFolders = func() []string {
		if protected {
			return []string{tools}
		}
		return nil
	}
	standingUserInstallFolder = func() string { return "" }
	standingPackageImage = func(candidate string, _ bool) bool { return identity.SamePathName(candidate, f.program) }
	oasetup.HeldImageMachineOwned = func(_ *os.File, path string) error {
		if adminOnly && strings.HasPrefix(strings.ToLower(path), strings.ToLower(tools)) {
			return nil
		}
		return os.ErrPermission
	}
	f.p, f.d, _ = registry3LegacyFixture(t)
	options, _ := isolatedRuntime(t)
	f.p.endpointFor = options.endpointFor
	f.p.installation = filepath.Join(tools, oasetup.InstallationDeclarationsDir)
	if err := os.Mkdir(f.p.installation, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(registry3LegacyFile("acme-chat", "acme-provider.exe"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, packageDeclarationFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.p.adoptProgramRegistrations(t.Context()); err != nil {
		t.Fatal(err)
	}
	if row := f.row(t); row.State != registration.StateEnabled {
		t.Fatal("the installed package did not register", row.State, row.Verification, row.VerificationReason)
	}
	return f
}

func (f *packageContinuityFixture) row(t *testing.T) registration.Registration {
	t.Helper()
	row, found := programRegistrationNow(f.d, identity.NormalizeSubjectProgram(f.program))
	if !found {
		t.Fatal("no registration at the package's program")
	}
	return row
}

// replace puts another build at the program's path while the runtime runs,
// as the package's installer does, and runs the installation pass the
// engines folder's watch requests.
func (f *packageContinuityFixture) replace(t *testing.T, code identity.Code, proof identity.Proof) {
	t.Helper()
	data, err := os.ReadFile(f.program)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.program, f.program+".aside-1"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.program, append(data, 1), 0o700); err != nil {
		t.Fatal(err)
	}
	f.image.code, f.image.proof = code, proof
	if !f.p.discoverInstallation(t.Context()) {
		t.Fatal("the installation pass did not run")
	}
}

// A replaced package program in the protected engines folder signed by the
// maker that signed the program before continues without a question, ours
// or another maker's, with a new generation. A changed maker, a signed
// program now unsigned, and a root that is not administrator-only wait for
// the person's review with the earlier generation.
func TestAReplacedPackageProgramContinuesOnlyForItsOwnMaker(t *testing.T) {
	unsigned := identity.Code{Status: "no signature"}
	for _, test := range []struct {
		name                 string
		runtime, first       identity.Code
		firstProof           identity.Proof
		next                 identity.Code
		nextProof            identity.Proof
		protected, continues bool
	}{
		{"our maker", continuityPublisher, continuityPublisher, identity.ProofBound, continuityPublisher, identity.ProofBound, true, true},
		{"another maker", continuityPublisher, otherMaker, identity.ProofBound, otherMaker, identity.ProofBound, true, true},
		{"the maker changed", continuityPublisher, otherMaker, identity.ProofBound, continuityPublisher, identity.ProofBound, true, false},
		{"signed then unsigned", continuityPublisher, otherMaker, identity.ProofBound, unsigned, identity.ProofUnsigned, true, false},
		{"another maker outside an administrator-only folder", continuityPublisher, otherMaker, identity.ProofBound, otherMaker, identity.ProofBound, false, false},
		{"unsigned then unsigned", continuityPublisher, unsigned, identity.ProofUnsigned, unsigned, identity.ProofUnsigned, true, true},
		{"unsigned then unsigned outside an administrator-only folder", continuityPublisher, unsigned, identity.ProofUnsigned, unsigned, identity.ProofUnsigned, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			// The package registered from an administrator-only folder; a root
			// that is no longer one when the program is replaced waits for the
			// person's review.
			f := newPackageContinuityFixture(t, test.runtime, test.first, test.firstProof, true)
			before := f.row(t)
			if !test.protected {
				standingInstallFolders = func() []string { return nil }
				integrationMachineCheck = func(string) error { return os.ErrPermission }
				oasetup.HeldImageMachineOwned = func(*os.File, string) error { return os.ErrPermission }
			}
			f.replace(t, test.next, test.nextProof)
			after := f.row(t)
			continued := after.State == registration.StateEnabled && after.Verification != registration.VerificationChanged && after.Epoch != before.Epoch
			if continued != test.continues {
				t.Fatalf("continued %t, want %t: %s %s %q, generation %s then %s", continued, test.continues, after.State, after.Verification, after.VerificationReason, before.Epoch, after.Epoch)
			}
			if !test.continues && after.Verification != registration.VerificationChanged {
				t.Fatalf("a replaced program that does not continue reads %s %q, want the person's review", after.Verification, after.VerificationReason)
			}
			if marks := f.d.programSelfEntries(); test.continues && len(marks) != 0 {
				t.Fatal("the update asked a question", marks)
			}
		})
	}
}

// restart reads the same Registry state and declarations with a new
// directory and provider owner, as the next runtime start does.
func (f *packageContinuityFixture) restart(t *testing.T) {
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

// An unsigned package program in the administrator-only engines folder
// replaced by another unsigned build continues while the runtime runs and
// at the runtime's next start alike. When the program fails the
// administrator-only check it waits for the person's review in both.
func TestAnUnsignedPackageUpdateReadsAsAtAStart(t *testing.T) {
	unsigned := identity.Code{Status: "no signature"}
	for _, adminOnly := range []bool{true, false} {
		running := newPackageContinuityFixtureChecked(t, continuityPublisher, unsigned, identity.ProofUnsigned, true, true)
		before := running.row(t)
		if !adminOnly {
			integrationMachineCheck = func(string) error { return os.ErrPermission }
		}
		running.replace(t, unsigned, identity.ProofUnsigned)
		live := running.row(t)
		started := newPackageContinuityFixtureChecked(t, continuityPublisher, unsigned, identity.ProofUnsigned, true, true)
		if !adminOnly {
			integrationMachineCheck = func(string) error { return os.ErrPermission }
		}
		data, err := os.ReadFile(started.program)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(started.program, append(data, 1), 0o700); err != nil {
			t.Fatal(err)
		}
		started.restart(t)
		start := started.row(t)
		t.Logf("administrator-only %t: while running %s %s %q; at a start %s %s %q", adminOnly, live.State, live.Verification, live.VerificationReason, start.State, start.Verification, start.VerificationReason)
		continued := live.Verification != registration.VerificationChanged && live.Epoch != before.Epoch
		if continued != adminOnly || (start.Verification != registration.VerificationChanged) != adminOnly {
			t.Fatalf("administrator-only %t: continued while running %t, at a start %s", adminOnly, continued, start.Verification)
		}
	}
}

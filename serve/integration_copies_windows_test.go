//go:build oa_identitytest && windows

package main

import (
	"bytes"
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// An account copy of another maker's integration, catalogued and newer,
// never replaces the copy an administrator placed in the machine
// integrations folder: the folder's name belongs to that image.
func TestNewerAccountCopyLeavesAdminIntegration(t *testing.T) {
	run, machineRoot := newIntegrationRun(t)
	accountRoot := t.TempDir()
	oasetup.IntegrationAccountRoot = func() string { return accountRoot }
	install := t.TempDir()
	identity.IdentityTestDeveloperMachine(t, true, install, func(string) error { return nil })
	runtimeImage := filepath.Join(install, "oa.exe")
	if err := os.WriteFile(runtimeImage, manifestPE([]byte(`{"runtime":"`+t.Name()+`"}`), false), 0o700); err != nil {
		t.Fatal(err)
	}
	accountVersion := identity.FileVersion{0, 9, 1, 0}
	savedName, savedVersion := oasetup.RuntimeImageName, oasetup.PackageVersion
	oasetup.RuntimeImageName = func() (string, error) { return runtimeImage, nil }
	accountMark := strings.ToLower(filepath.Base(accountRoot))
	oasetup.PackageVersion = func(f *os.File) (identity.FileVersion, bool, error) {
		if strings.Contains(strings.ToLower(f.Name()), accountMark) {
			return accountVersion, true, nil
		}
		return identity.FileVersion{0, 9, 1, 0}, true, nil
	}
	t.Cleanup(func() { oasetup.RuntimeImageName, oasetup.PackageVersion = savedName, savedVersion })

	// The name moves with its rules, as the runtime's rights owner does.
	var takers []string
	run.d.takeOverName = func(_ context.Context, _ string, to rwire.Subject) (string, error) {
		takers = append(takers, to.Program)
		return "", nil
	}
	placeIntegration(t, run, machineRoot)
	machineProgram := run.program
	run.discover(t)
	if _, f, ok := run.entry(); !ok || !oasetup.SamePrograms(f.Source.Program, machineProgram) {
		t.Fatalf("the machine copy did not register: %v %+v", ok, f.Source)
	}
	accountProgram := filepath.Join(accountRoot, "comfyui", "comfyui.exe")
	if err := os.MkdirAll(filepath.Dir(accountProgram), 0o700); err != nil {
		t.Fatal(err)
	}
	writeUnsignedImage(t, accountProgram, "ComfyUI", true)
	data, err := os.ReadFile(accountProgram)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(install, "catalogs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(install, "catalogs", "0.9.1.sha256"), []byte("floor 0.9.0\n"+buildSHA(data)+" comfyui.exe 0.9.2\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Equal versions: the machine copy stays.
	run.discover(t)
	if _, f, ok := run.entry(); !ok || !oasetup.SamePrograms(f.Source.Program, machineProgram) {
		t.Fatalf("an account copy of the same version replaced the machine copy: %v %+v", ok, f.Source)
	}
	// A newer account copy replaces it.
	// A newer account copy leaves it too: another maker's name belongs to
	// the image an administrator placed in its machine folder.
	accountVersion = identity.FileVersion{0, 9, 2, 0}
	run.discover(t)
	if _, f, ok := run.entry(); !ok || !oasetup.SamePrograms(f.Source.Program, machineProgram) {
		t.Fatalf("a newer account copy took an administrator's integration name: %v %+v", ok, f.Source)
	}
	for _, taker := range takers {
		if oasetup.SamePrograms(taker, accountProgram) {
			t.Fatal("a newer account copy took over the app's name")
		}
	}
}

// An account copy signed by another publisher, with a higher version than
// the machine copy, does not count against it: only an image with this
// runtime's authority takes part in the version rule. The machine
// registration and its rules stay, and one log line says why.
func TestForeignSignedAccountCopyLeavesMachineHelper(t *testing.T) {
	run, machineRoot := newIntegrationRun(t)
	accountRoot := t.TempDir()
	oasetup.IntegrationAccountRoot = func() string { return accountRoot }
	install := t.TempDir()
	identity.IdentityTestDeveloperMachine(t, true, install, func(string) error { return nil })
	runtimeImage := filepath.Join(install, "oa.exe")
	if err := os.WriteFile(runtimeImage, manifestPE([]byte(`{"runtime":"`+t.Name()+`"}`), false), 0o700); err != nil {
		t.Fatal(err)
	}
	accountMark := strings.ToLower(filepath.Base(accountRoot))
	savedName, savedVersion, savedPublisher := oasetup.RuntimeImageName, oasetup.PackageVersion, oasetup.ApplicationImagePublisher
	oasetup.RuntimeImageName = func() (string, error) { return runtimeImage, nil }
	oasetup.PackageVersion = func(f *os.File) (identity.FileVersion, bool, error) {
		if strings.Contains(strings.ToLower(f.Name()), accountMark) {
			return identity.FileVersion{0, 9, 2, 0}, true, nil
		}
		return identity.FileVersion{0, 9, 1, 0}, true, nil
	}
	// The held image's own verdict, so the injected signer reaches it.
	oasetup.ApplicationImagePublisher = func(f *os.File, _ string) (identity.Code, identity.Proof, string, error) {
		return identity.VerifyHeldFilePublisher(f, nil)
	}
	t.Cleanup(func() {
		oasetup.RuntimeImageName, oasetup.PackageVersion, oasetup.ApplicationImagePublisher = savedName, savedVersion, savedPublisher
	})

	placeIntegration(t, run, machineRoot)
	machineProgram := run.program
	run.discover(t)
	if _, f, ok := run.entry(); !ok || !oasetup.SamePrograms(f.Source.Program, machineProgram) {
		t.Fatalf("the machine copy did not register: %v %+v", ok, f.Source)
	}
	accountProgram := filepath.Join(accountRoot, "comfyui", "comfyui.exe")
	if err := os.MkdirAll(filepath.Dir(accountProgram), 0o700); err != nil {
		t.Fatal(err)
	}
	writeUnsignedImage(t, accountProgram, "ComfyUI", true)
	data, err := os.ReadFile(accountProgram)
	if err != nil {
		t.Fatal(err)
	}
	foreign := identity.Code{Trusted: true, Organization: "Other Publisher Inc", CommonName: "Other Publisher Inc", Country: "US", Product: "ComfyUI", OriginalName: "comfyui.exe"}
	identity.IdentityTestTrust(t, map[string]identity.Code{buildSHA(data): foreign})
	identity.IdentityTestPublisherKeys(t, map[string]string{buildSHA(data): "authenticode-dn-sha256:" + strings.Repeat("cd", 32)})

	moved := 0
	run.d.takeOverName = func(context.Context, string, rwire.Subject) (string, error) { moved++; return "", nil }
	var logged bytes.Buffer
	saved := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(saved) })

	run.discover(t)
	if _, f, ok := run.entry(); !ok || !oasetup.SamePrograms(f.Source.Program, machineProgram) {
		t.Fatalf("a foreign-signed account copy replaced the machine copy: %v %+v", ok, f.Source)
	}
	if moved != 0 {
		t.Fatalf("the machine helper's name and rules moved %d times", moved)
	}
	if strings.Contains(logged.String(), "the account copy of an integration is newer") {
		t.Fatalf("the version rule chose the foreign-signed account copy:\n%s", logged.String())
	}
	if n := strings.Count(logged.String(), "an account copy that does not hold the app's name does not count against the machine copy"); n != 1 {
		t.Fatalf("want one log line for the foreign copy, got %d:\n%s", n, logged.String())
	}
}

// With a machine copy and an account copy of one integration, the copy with
// the higher version is the one chosen, and the machine copy at equal
// versions. Setup's newer machine copy takes the choice back from the
// person's account copy, and every later pass with the same files chooses
// the same copy: nothing changes at a start.
func TestNewerMachineCopyTakesTheChoiceBackAndKeepsIt(t *testing.T) {
	run := newPublisherRun(t)
	run.program = run.place(t, run.machineRoot, "Acme", identity.FileVersion{0, 9, 1, 0}, false)
	accountProgram := run.place(t, run.accountRoot, "Acme", identity.FileVersion{0, 9, 2, 0}, true)
	run.sign(t)
	digestOf := func(program string) string {
		t.Helper()
		data, err := os.ReadFile(program)
		if err != nil {
			t.Fatal(err)
		}
		return buildSHA(data)
	}
	machineDigest, accountDigest := digestOf(run.program), digestOf(accountProgram)
	chosen := func() string {
		t.Helper()
		var got []string
		copies, _ := run.d.chooseIntegrationCopies(run.ctx, oasetup.InstalledIntegrations())
		for _, f := range copies {
			if filepath.Base(f.Folder) == "comfyui" {
				got = append(got, f.Folder)
			}
		}
		if len(got) != 1 {
			t.Fatalf("chosen copies %v, want one", got)
		}
		return got[0]
	}
	machineFolder, accountFolder := filepath.Dir(run.program), filepath.Dir(accountProgram)
	for pass := range 3 {
		if got := chosen(); !oasetup.SamePrograms(got, accountFolder) {
			t.Fatalf("pass %d: the newer account copy is not chosen: %s", pass, got)
		}
	}
	run.versions[machineDigest] = identity.FileVersion{0, 9, 3, 0}
	for pass := range 3 {
		if got := chosen(); !oasetup.SamePrograms(got, machineFolder) {
			t.Fatalf("pass %d: Setup's newer machine copy is not chosen: %s", pass, got)
		}
	}
	run.versions[accountDigest] = run.versions[machineDigest]
	if got := chosen(); !oasetup.SamePrograms(got, machineFolder) {
		t.Fatalf("at equal versions the machine copy is not chosen: %s", got)
	}
}

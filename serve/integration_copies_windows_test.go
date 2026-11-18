//go:build oa_identitytest && windows

package main

import (
	"bytes"
	"context"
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
	integrationAccountRoot = func() string { return accountRoot }
	install := t.TempDir()
	identity.IdentityTestDeveloperMachine(t, true, install, func(string) error { return nil })
	runtimeImage := filepath.Join(install, "oa.exe")
	if err := os.WriteFile(runtimeImage, manifestPE([]byte(`{"runtime":"`+t.Name()+`"}`), false), 0o700); err != nil {
		t.Fatal(err)
	}
	accountVersion := identity.FileVersion{0, 9, 1, 0}
	savedName, savedVersion := runtimeImageName, packageVersion
	runtimeImageName = func() (string, error) { return runtimeImage, nil }
	accountMark := strings.ToLower(filepath.Base(accountRoot))
	packageVersion = func(f *os.File) (identity.FileVersion, bool, error) {
		if strings.Contains(strings.ToLower(f.Name()), accountMark) {
			return accountVersion, true, nil
		}
		return identity.FileVersion{0, 9, 1, 0}, true, nil
	}
	t.Cleanup(func() { runtimeImageName, packageVersion = savedName, savedVersion })

	// The name moves with its rules, as the runtime's rights owner does.
	var takers []string
	run.d.takeOverName = func(_ context.Context, _ string, to rwire.Subject) (string, error) {
		takers = append(takers, to.Program)
		return "", nil
	}
	placeIntegration(t, run, machineRoot)
	machineProgram := run.program
	run.d.discoverIntegrations(run.ctx)
	if _, f, ok := run.entry(); !ok || !samePrograms(f.Source.Program, machineProgram) {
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
	run.d.discoverIntegrations(run.ctx)
	if _, f, ok := run.entry(); !ok || !samePrograms(f.Source.Program, machineProgram) {
		t.Fatalf("an account copy of the same version replaced the machine copy: %v %+v", ok, f.Source)
	}
	// A newer account copy replaces it.
	// A newer account copy leaves it too: another maker's name belongs to
	// the image an administrator placed in its machine folder.
	accountVersion = identity.FileVersion{0, 9, 2, 0}
	run.d.discoverIntegrations(run.ctx)
	if _, f, ok := run.entry(); !ok || !samePrograms(f.Source.Program, machineProgram) {
		t.Fatalf("a newer account copy took an administrator's integration name: %v %+v", ok, f.Source)
	}
	for _, taker := range takers {
		if samePrograms(taker, accountProgram) {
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
	integrationAccountRoot = func() string { return accountRoot }
	install := t.TempDir()
	identity.IdentityTestDeveloperMachine(t, true, install, func(string) error { return nil })
	runtimeImage := filepath.Join(install, "oa.exe")
	if err := os.WriteFile(runtimeImage, manifestPE([]byte(`{"runtime":"`+t.Name()+`"}`), false), 0o700); err != nil {
		t.Fatal(err)
	}
	accountMark := strings.ToLower(filepath.Base(accountRoot))
	savedName, savedVersion, savedPublisher := runtimeImageName, packageVersion, applicationImagePublisher
	runtimeImageName = func() (string, error) { return runtimeImage, nil }
	packageVersion = func(f *os.File) (identity.FileVersion, bool, error) {
		if strings.Contains(strings.ToLower(f.Name()), accountMark) {
			return identity.FileVersion{0, 9, 2, 0}, true, nil
		}
		return identity.FileVersion{0, 9, 1, 0}, true, nil
	}
	// The held image's own verdict, so the injected signer reaches it.
	applicationImagePublisher = func(f *os.File, _ string) (identity.Code, identity.Proof, string, error) {
		return identity.VerifyHeldFilePublisher(f, nil)
	}
	t.Cleanup(func() {
		runtimeImageName, packageVersion, applicationImagePublisher = savedName, savedVersion, savedPublisher
	})

	placeIntegration(t, run, machineRoot)
	machineProgram := run.program
	run.d.discoverIntegrations(run.ctx)
	if _, f, ok := run.entry(); !ok || !samePrograms(f.Source.Program, machineProgram) {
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

	run.d.discoverIntegrations(run.ctx)
	if _, f, ok := run.entry(); !ok || !samePrograms(f.Source.Program, machineProgram) {
		t.Fatalf("a foreign-signed account copy replaced the machine copy: %v %+v", ok, f.Source)
	}
	if moved != 0 {
		t.Fatalf("the machine helper's name and rules moved %d times", moved)
	}
	if strings.Contains(logged.String(), "the account copy of an integration is newer") {
		t.Fatalf("the version rule chose the foreign-signed account copy:\n%s", logged.String())
	}
	if n := strings.Count(logged.String(), "an account copy without this runtime's authority does not count against the machine copy"); n != 1 {
		t.Fatalf("want one log line for the foreign copy, got %d:\n%s", n, logged.String())
	}
}

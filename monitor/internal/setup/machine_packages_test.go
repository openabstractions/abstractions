package setup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The elevated install reads the package it placed in the machine packages
// folder, held there and checked against its pin.
func TestElevatedInstallReadsThePackagesFolder(t *testing.T) {
	folder := t.TempDir()
	data := []byte("OpenAbstractions for ComfyUI 0.9.1")
	sum := sha256.Sum256(data)
	name := "integration-E850FD30-7D24-59C1-8625-AD2F515808B9-0.9.1.msi"
	if err := os.WriteFile(filepath.Join(folder, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
	oldFolder, oldOwned := machinePackagesFolder, machineOwnedPackage
	t.Cleanup(func() { machinePackagesFolder, machineOwnedPackage = oldFolder, oldOwned })
	machinePackagesFolder = func() string { return folder }
	machineOwnedPackage = func(HeldProgram) error { return nil }
	release := IntegrationRelease{UpgradeCode: "{E850FD30-7D24-59C1-8625-AD2F515808B9}", App: "comfyui", Version: "0.9.1",
		MinCore: "0.9.1", File: name, SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(data)),
		ProductCode: "{8E9CCBBD-4996-401F-8712-7366BB717946}"}
	p := Catalog{}.integrationPackage(release, "OpenAbstractions for ComfyUI")
	p.Elevated = true

	var ran []string
	run := func(_ context.Context, path, action string) error { ran = append(ran, path+" "+action); return nil }
	// A nil transfer refuses every download: the package must come from the folder.
	if err := p.applySource(t.Context(), "update", nil, run); err != nil {
		t.Fatalf("the folder's package did not install: %v", err)
	}
	if want := filepath.Join(folder, name) + " update"; len(ran) != 1 || ran[0] != want {
		t.Fatalf("ran %q, want %q", ran, want)
	}

	changed := append([]byte(nil), data...)
	changed[0] ^= 1
	if err := os.WriteFile(filepath.Join(folder, name), changed, 0o600); err != nil {
		t.Fatal(err)
	}
	ran = nil
	err := p.applySource(t.Context(), "update", nil, run)
	if err == nil || len(ran) != 0 || !strings.Contains(err.Error(), "does not match its package") {
		t.Fatalf("a changed byte: err %v, ran %q; want a refusal naming the cause and nothing run", err, ran)
	}

	if err := os.WriteFile(filepath.Join(folder, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
	machineOwnedPackage = oldOwned
	ran = nil
	err = p.applySource(t.Context(), "update", nil, run)
	if err == nil || len(ran) != 0 || !strings.Contains(err.Error(), "OpenAbstractions for ComfyUI's package in OpenAbstractions' packages folder is refused") {
		t.Fatalf("a package outside the machine install folder: err %v, ran %q; want a refusal and nothing run", err, ran)
	}
}

// An account's pass on a core that carries no package: the install folder
// has no packages folder, and a file a 0.9.0 core left there is never read.
// The package comes from beside Setup; with no file beside Setup and no
// download the installed package stays as it is and the pass reports the
// package unavailable, no failed install.
func TestAccountPassWithNoPackagesFolder(t *testing.T) {
	data := []byte("OpenAbstractions for ComfyUI 0.9.1")
	sum := sha256.Sum256(data)
	name := "OpenAbstractions-for-ComfyUI-0.9.1.msi"
	install := t.TempDir()
	oldFolder, oldOwned, oldSource := machinePackagesFolder, machineOwnedPackage, SetupSourceFolder
	t.Cleanup(func() { machinePackagesFolder, machineOwnedPackage, SetupSourceFolder = oldFolder, oldOwned, oldSource })
	machinePackagesFolder = func() string { return filepath.Join(install, "packages") }
	machineOwnedPackage = func(HeldProgram) error { return nil }
	SetupSourceFolder = ""
	release := IntegrationRelease{UpgradeCode: "{E850FD30-7D24-59C1-8625-AD2F515808B9}", App: "comfyui", Version: "0.9.1",
		MinCore: "0.9.1", File: name, SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(data)),
		ProductCode: "{8E9CCBBD-4996-401F-8712-7366BB717946}"}
	p := Catalog{}.integrationPackage(release, "OpenAbstractions for ComfyUI")
	var ran []string
	run := func(_ context.Context, path, action string) error { ran = append(ran, path); return nil }

	err := p.applySource(t.Context(), "update", nil, run)
	if !errors.Is(err, ErrIntegrationPackageUnavailable) || len(ran) != 0 {
		t.Fatalf("no packages folder, nothing beside Setup: err %v, ran %q; want the package unavailable and nothing run", err, ran)
	}

	// A file an earlier core left in the install's packages folder.
	if err := os.MkdirAll(filepath.Join(install, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(install, "packages", name), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.applySource(t.Context(), "update", nil, run); !errors.Is(err, ErrIntegrationPackageUnavailable) || len(ran) != 0 {
		t.Fatalf("the account's pass read the packages folder: err %v, ran %q", err, ran)
	}

	setupFolder := t.TempDir()
	if err := os.MkdirAll(filepath.Join(setupFolder, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(setupFolder, "packages", name), data, 0o600); err != nil {
		t.Fatal(err)
	}
	SetupSourceFolder = setupFolder
	if err := p.applySource(t.Context(), "update", nil, run); err != nil || len(ran) != 1 || ran[0] != filepath.Join(setupFolder, "packages", name) {
		t.Fatalf("the package beside Setup: err %v, ran %q", err, ran)
	}
}

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// admittedHoldsFixture installs a cpu engine package's manifest under a test
// packages root as the engine installer admits it, and returns its folder.
func admittedHoldsFixture(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(enginePackageFixture(t, "held-engine", "cpu"), enginePackageManifest))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	dir := filepath.Join(root, "held-engine", "1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, enginePackageManifest), data, 0o600); err != nil {
		t.Fatal(err)
	}
	savedCatalog, savedRoot := engineCatalog, enginePackagesRoot
	engineCatalog = []engineCatalogEntry{{Name: "held-engine", Version: "1", Publisher: engineCatalogPublisher, ManifestSHA256: sumOf(data)}}
	enginePackagesRoot = func() (string, error) { return root, nil }
	t.Cleanup(func() { engineCatalog, enginePackagesRoot = savedCatalog, savedRoot })
	return dir
}

// An admitted package's memory hold goes only to the installed model host;
// another program that names the admitted folder gets none and one log line.
func TestAdmittedEnginePackageHoldsOnlyForTheInstalledModelHost(t *testing.T) {
	dir := admittedHoldsFixture(t)
	host := fakeModelhostd(t)
	savedHost := engineInstallHost
	engineInstallHost = func() string { return host }
	t.Cleanup(func() { engineInstallHost = savedHost })
	var logged []string
	p := &runtimeProviders{report: func(err error) { logged = append(logged, err.Error()) }}
	declare := func(program string) providerDeclaration {
		return providerDeclaration{Name: "held", Program: program,
			Arguments: []string{servePackageCommand, "--endpoint", providerEndpointToken, "--package", dir}}
	}
	if held := p.enginePackageHolds(declare(host)); len(held) != 1 || held[0] != resourceMemory {
		t.Fatalf("the installed model host holds %v", held)
	}
	other := filepath.Join(t.TempDir(), "other.exe")
	if held := p.enginePackageHolds(declare(other)); len(held) != 0 {
		t.Fatalf("another program holds %v", held)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "not the installed model host") {
		t.Fatalf("log lines %q", logged)
	}
}

//go:build windows

package main

import (
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"
)

// The catalogue helper may be the one its integration MSI installed under
// the machine integrations root when only administrators can change it. A
// helper elsewhere, or one a user could change, is refused.
func TestCatalogueHostAcceptsOnlyTheAdminInstalledHelper(t *testing.T) {
	root := t.TempDir()
	machine := oasetup.IntegrationMachineRoot
	trusted := catalogueInstalledTrusted
	oasetup.IntegrationMachineRoot = func() string { return root }
	t.Cleanup(func() { oasetup.IntegrationMachineRoot, catalogueInstalledTrusted = machine, trusted })
	installed := filepath.Join(root, catalogueAgentApplication, catalogueAgentApplication+".exe")
	if err := os.MkdirAll(filepath.Dir(installed), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installed, []byte("helper"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The real check refuses the helper in this folder, where the test's
	// user can add files beside it.
	if _, _, err := catalogueHostProgram(applicationAgentImage{Program: installed}); err == nil {
		t.Fatal("a helper in a folder users can add files to was accepted")
	}
	var checked string
	catalogueInstalledTrusted = func(program string) error { checked = program; return nil }
	program, admin, err := catalogueHostProgram(applicationAgentImage{Program: installed})
	if err != nil || !admin || program != installed || checked != installed {
		t.Fatalf("the MSI-installed helper: %q %v %v (checked %q)", program, admin, err, checked)
	}
	catalogueInstalledTrusted = func(string) error { return errors.New("a user can change it") }
	if _, _, err := catalogueHostProgram(applicationAgentImage{Program: installed}); err == nil {
		t.Fatal("a helper a user can change was accepted")
	}
	catalogueInstalledTrusted = func(string) error { return nil }
	elsewhere := filepath.Join(t.TempDir(), catalogueAgentApplication, catalogueAgentApplication+".exe")
	if _, admin, err := catalogueHostProgram(applicationAgentImage{Program: elsewhere}); err == nil || admin {
		t.Fatal("a helper outside the machine integrations root was accepted")
	}
}

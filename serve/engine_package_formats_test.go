package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// The formats the hf:// resolver picks among are those the installed engine
// packages' manifests list: the engine template's safetensors.
func TestInstalledPackageFormatsComeFromTheManifests(t *testing.T) {
	tools := t.TempDir()
	root := filepath.Join(tools, enginePackagesDir, "engine-template")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	template, err := os.ReadFile(filepath.Join("..", "adopters", "engine-template", "manifest", enginePackageManifest))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, enginePackageManifest), template, 0o600); err != nil {
		t.Fatal(err)
	}
	saved := accountEnginePackagesRoot
	t.Cleanup(func() { accountEnginePackagesRoot = saved })
	accountEnginePackagesRoot = func() (string, error) { return filepath.Join(tools, "account"), nil }
	p := &runtimeProviders{installation: filepath.Join(tools, oasetup.InstallationDeclarationsDir)}
	if got := p.installedPackageFormats(); !slices.Equal(got, []string{"safetensors"}) {
		t.Fatalf("formats %v", got)
	}
	if got := (&runtimeProviders{}).installedPackageFormats(); len(got) != 0 {
		t.Fatalf("with no installation: %v", got)
	}
}

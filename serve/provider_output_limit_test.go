package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	router "github.com/openabstractions/abstraction-router/go"
)

// A model host's chat models take the output limit the oa-engine.json of
// the engine package holding its program states; a program outside a
// package root states none.
func TestModelHostOutputLimitComesFromItsPackage(t *testing.T) {
	raw, err := os.ReadFile(privateInput(t, "..", "adopters", "llamacpp", "manifest", "oa-engine.json"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := engine.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	if m.Profile == nil {
		m.Profile = map[string]engine.Raw{}
	}
	m.Profile["output"] = "32768"
	root := filepath.Join(t.TempDir(), enginePackagesDir, "llamacpp")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, enginePackageManifest), engine.Encode(m), 0o600); err != nil {
		t.Fatal(err)
	}
	models, profiles := []string{"qwen"}, []string{router.ProfileChat}
	got := modelHostOutputLimits(filepath.Join(root, "llamacpp-provider.exe"), models, profiles)
	if got["qwen"] != 32768 {
		t.Fatalf("output limits %v, want qwen at the package's 32768", got)
	}
	if got := modelHostOutputLimits(filepath.Join(t.TempDir(), "modelhostd.exe"), models, profiles); got != nil {
		t.Fatalf("a program outside a package root states %v", got)
	}
}

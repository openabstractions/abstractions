package product

import (
	"slices"
	"testing"
)

// Every Setup engine's install declaration uses only known closed words, and
// one engine at most holds its selection in its provider, whose program the
// component table names.
func TestSetupEnginesUseKnownWords(t *testing.T) {
	held := 0
	for provider, engine := range setupEngines {
		in := engine.Install
		for field, word := range in.words() {
			if !slices.Contains(setupInstallWords[field], word) {
				t.Fatalf("Setup engine %s declares the unknown %s %q", provider, field, word)
			}
		}
		if in.Selection != "" {
			held++
			if _, ok := SetupProgram(provider); !ok {
				t.Fatalf("Setup engine %s holds its selection in a provider no component ships", provider)
			}
		}
	}
	if len(EngineInstall{}.words()) != len(setupInstallWords) {
		t.Fatal("a closed-word field of EngineInstall is not checked")
	}
	if held > 1 {
		t.Fatalf("%d Setup engines hold their selection in their provider; Setup drives one", held)
	}
}

// A word outside its field's closed words reads as empty when Setup reads
// the declaration.
func TestSetupFeatureInstallReadsAnUnknownWordAsEmpty(t *testing.T) {
	saved := setupEngines
	t.Cleanup(func() { setupEngines = saved })
	setupEngines = map[string]setupEngine{"x": {Component: "x-engine", Install: EngineInstall{Feature: "x", PictureOffers: "every-other", StagedInstall: "provider-runtime"}}}
	in, ok := SetupFeatureInstall("x", "")
	if !ok || in.PictureOffers != "" || in.StagedInstall != "provider-runtime" {
		t.Fatalf("declaration read %+v %v", in, ok)
	}
	if in, ok := SetupFeatureInstall("", "x-engine"); !ok || in.Feature != "x" {
		t.Fatalf("by component %+v %v", in, ok)
	}
}

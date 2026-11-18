package setup

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// fixtureEngineIdentity is a fixture engine package's install identity; its
// install declaration is test data and the release has none.
const fixtureEngineIdentity = "fixture-engine"

func init() {
	testEngineInstalls[fixtureEngineIdentity] = product.EngineInstall{Identity: fixtureEngineIdentity,
		Feature: "fixture-feature", Root: "OA/e/fixture/{version}"}
}

// A second engine package with its install declaration gets its engine
// feature check and its install folder with no code change: Setup reads the
// declaration by the package's install identity.
func TestFixtureEnginePackageInstallsByItsDeclaration(t *testing.T) {
	a := selectionProviderArtifact(t)
	a.InstallIdentity = fixtureEngineIdentity
	home, err := CurrentHome()
	if err != nil {
		t.Fatal(err)
	}
	destination, err := installPath(a)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home.Data, "OA", "e", "fixture", a.Version); destination != want {
		t.Fatalf("install folder %s, want %s", destination, want)
	}
	runner := NewRunner(Journal{Path: filepath.Join(t.TempDir(), "setup", "plan.json")}, nil)
	runner.featureCheck = func() (FeatureStatus, error) { return FeatureStatus{Reason: "the fixture feature is absent"}, nil }
	if err := runner.requireEngineFeature(a); err == nil || err.Error() != "the fixture feature is absent" {
		t.Fatalf("a declared feature that is absent: %v", err)
	}
	runner.featureCheck = func() (FeatureStatus, error) { return FeatureStatus{Available: true, Installed: true}, nil }
	if err := runner.requireEngineFeature(a); err != nil {
		t.Fatalf("a declared feature that is present: %v", err)
	}
	a.InstallIdentity = "undeclared-app"
	runner.featureCheck = func() (FeatureStatus, error) {
		t.Fatal("an undeclared package read an engine feature")
		return FeatureStatus{}, nil
	}
	if err := runner.requireEngineFeature(a); err != nil {
		t.Fatalf("an undeclared package: %v", err)
	}
	if destination, err := installPath(a); err != nil || destination != filepath.Join(home.Data, "OpenAbstractions", "apps", "undeclared-app", a.Version) {
		t.Fatalf("an undeclared package's folder %s, %v", destination, err)
	}
}

// The release's engine packages declare their features, folders and install
// handlers beside their Catalog entries.
func TestReleaseEngineInstallDeclarations(t *testing.T) {
	for _, engine := range []string{selectionProviderID, theNoiseProviderID, pyTorchProviderID} {
		spec := product.SetupEngine(engine)
		declared, ok := product.SetupEngineInstall(spec.Install.Identity)
		if !ok || declared != spec.Install || declared.Feature == "" {
			t.Fatalf("%s declares %+v", engine, declared)
		}
		if !slices.Contains([]AppID{SelectionEngine, TheNoise, PyTorch}, AppID(declared.Feature)) {
			t.Fatalf("%s names the unknown feature %q", engine, declared.Feature)
		}
		if declared.Root != "" && !strings.Contains(declared.Root, "{version}") {
			t.Fatalf("%s's install root %q has no version", engine, declared.Root)
		}
	}
	if theNoise := checkedEngineArtifact(); theNoise.InstallIdentity != product.SetupEngine(theNoiseProviderID).Install.Identity {
		t.Fatalf("TheNoise's pin %q and its declaration differ", theNoise.InstallIdentity)
	}
}

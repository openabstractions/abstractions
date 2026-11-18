package setup

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The setup step's picture engine (Runner.StepPictureEngine) comes from
// Setup's ranked engines and this computer, with no app's choice: PyTorch on
// a Strix Halo card when its reviewed package is preparable and the core has
// its adapter, the Lemonade engine on every other computer and while
// PyTorch's package is still pending. It reads the registry only.
func TestStepPictureEngineFitsTheComputer(t *testing.T) {
	strix := []string{`PCI\VEN_1002&DEV_1586&SUBSYS_38291043&REV_C1`}
	other := []string{`PCI\VEN_10DE&DEV_2684&SUBSYS_16F31043&REV_A1`}
	if got := graphicsOf(append(strix, other...)); !slices.Equal(got, []string{"gfx1151"}) {
		t.Fatalf("graphics = %v", got)
	}
	ready := Artifact{Version: "2.11.0", SourceCommit: strings.Repeat("a", 40),
		SourceURL: "https://github.com/openabstractions/abstraction-provider-pytorch/commit/" + strings.Repeat("a", 40),
		Platform:  "windows/amd64", URL: "https://github.com/openabstractions/redist/releases/download/v0.8.0/inputs.zip",
		SHA256: strings.Repeat("b", 64), Bytes: 1673323779, PeakBytes: 3 << 30, License: "PSF-2.0, BSD-3-Clause and bundled notices",
		Publisher: "OpenAbstractions", Signature: "unsigned", InstallIdentity: "pt", Action: "archive_per_user",
		SourceArchiveURL:    "https://github.com/openabstractions/redist/releases/download/v0.8.0/source.zip",
		SourceArchiveSHA256: strings.Repeat("c", 64), SourceArchiveBytes: 1 << 20}
	// Every x64 core installs the PyTorch adapter; Setup only reads it.
	added := func(AppID) (FeatureStatus, error) { return FeatureStatus{Available: true, Installed: true}, nil }
	missing := func(AppID) (FeatureStatus, error) {
		return adapterPresence(filepath.Join(t.TempDir(), "tools", "Abstraction Panel.exe"), "pytorchd.exe", "PyTorch Image"), nil
	}
	for _, tc := range []struct {
		name     string
		hardware []string
		pinned   bool
		feature  func(AppID) (FeatureStatus, error)
		want     AppID
		fallback string
	}{
		{"strix with the reviewed package", strix, true, added, PyTorch, ""},
		{"another card", other, true, added, SelectionEngine, ""},
		{"no card read", nil, true, added, SelectionEngine, ""},
		{"package still pending", strix, false, added, SelectionEngine, fallbackNoPackage},
		{"core without the feature", strix, true, missing, SelectionEngine, fallbackNoFeature},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hardware := tc.hardware
			old := machineGraphics
			machineGraphics = func() ([]string, error) { return hardware, nil }
			t.Cleanup(func() { machineGraphics = old })
			catalog := NewCatalog()
			if tc.pinned {
				for i := range catalog.Components {
					if catalog.Components[i].ID == "pytorch-engine" {
						pin := ready
						catalog.Components[i].Pending, catalog.Components[i].Artifact = "", &pin
					}
				}
			}
			r := NewRunner(Journal{Path: filepath.Join(t.TempDir(), "setup", "plan.json"), catalogOverride: &catalog}, nil)
			got, fallback, err := r.StepPictureEngine(context.Background(), tc.feature)
			if err != nil || got != tc.want || fallback != tc.fallback {
				t.Fatalf("engine = %q, %q, %v; want %q, %q", got, fallback, err, tc.want, tc.fallback)
			}
		})
	}
	if !slices.Equal(NewCatalog().PictureEngines, []AppID{PyTorch, SelectionEngine}) {
		t.Fatalf("picture engines = %v", NewCatalog().PictureEngines)
	}
	if ApprovedBF16Plan().PictureEngine() != SelectionEngine || testOfferPlan("flux2-klein-4b-compact").PictureEngine() != PyTorch {
		t.Fatal("a reviewed picture plan runs in another engine than Setup's")
	}
	if regexp.MustCompile(`(?i)comfy|open[ _-]?code|lemonade`).MatchString(fallbackNoPackage + fallbackNoFeature) {
		t.Fatal("a fallback sentence names an engine product")
	}
	if PictureHost(PyTorch) != "pytorch-image" || PictureHost(SelectionEngine) != "lemonade-image" || PictureHost(ComfyUI) != "" {
		t.Fatal("picture hosts differ from the providers' declaration names")
	}
}

// engineWorld is Setup's plan journal over the fixture catalog with a real
// Lemonade engine archive and a fake public transfer.
func engineWorld(t *testing.T) (Runner, *fakeTransfer) {
	t.Helper()
	standInHome(t)
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	file, err := writer.Create("lemonade/lemond.exe")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte("fixed executable bytes")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	data := archive.Bytes()
	sum := sha256.Sum256(data)
	c := fixtureCatalog()
	for i := range c.Components {
		if c.Components[i].ID == "lemonade-engine" {
			c.Components[i].Artifact.SHA256 = hex.EncodeToString(sum[:])
			c.Components[i].Artifact.Bytes = int64(len(data))
			c.Components[i].Artifact.PeakBytes = 1024
		}
	}
	f := &fakeTransfer{state: "running", bytes: data}
	r := NewRunner(Journal{Path: filepath.Join(t.TempDir(), "plan.json"), catalogOverride: &c}, f)
	r.healthCheck = func(context.Context, string, Artifact, string) error { return nil }
	return r, f
}

// The engine owner: the offer names the package plan and what it still
// downloads; StepEngine records that plan, adds the feature once and
// advances the package to installed one transition per call.
func TestStepEngineInstallsThroughTheRunner(t *testing.T) {
	ctx := context.Background()
	r, f := engineWorld(t)
	feature := FeatureStatus{Available: true}
	offer, err := r.StepEngineOffer(ctx, feature, SelectionEngine)
	if err != nil || offer.Reason != "" || offer.EngineReady || offer.PackageBytes == 0 || len(offer.Packages) != 1 || offer.Packages[0] != SelectionEngine {
		t.Fatalf("offer = %+v, %v", offer, err)
	}
	adds := 0
	add := func(context.Context) (FeatureStatus, error) {
		adds++
		feature.Installed = true
		return feature, nil
	}
	read := func() (FeatureStatus, error) { return feature, nil }
	done := false
	for step := 0; step < 12 && !done; step++ {
		if done, err = r.StepEngine(ctx, offer, read, add); err != nil {
			t.Fatalf("step %d: %v", step, err)
		}
		f.state = "complete"
	}
	if !done || adds != 1 || f.reserve != 1 {
		t.Fatalf("done %v feature adds %d reserves %d", done, adds, f.reserve)
	}
	state, _ := r.Journal.Load(ctx)
	if state.Plan.ID != offer.PlanID || state.Effects["lemonade-engine"].Phase != Installed {
		t.Fatalf("journal = %+v", state)
	}
	again, err := r.StepEngineOffer(ctx, feature, SelectionEngine)
	if err != nil || !again.EngineReady || again.PackageBytes != 0 || again.PlanID != offer.PlanID {
		t.Fatalf("offer after install = %+v, %v", again, err)
	}
	// A package plan other than the answered one is refused.
	changed := offer
	changed.PlanID = "another-plan"
	changed.Packages = []AppID{SelectionEngine, TheNoise}
	if _, err := r.StepEngine(ctx, changed, read, add); err == nil {
		t.Fatal("a changed engine plan was accepted")
	}
	if after, _ := r.Journal.Load(ctx); after.Plan.ID != offer.PlanID {
		t.Fatalf("a refused plan replaced the answered one: %s", after.Plan.ID)
	}
}

// An earlier One Install plan's choices stay in the engine plan, so its
// installed packages keep their records.
func TestStepEngineKeepsTheEarlierChoices(t *testing.T) {
	ctx := context.Background()
	r, _ := engineWorld(t)
	if _, err := r.Start(ctx, []AppID{fixtureApp}); err != nil {
		t.Fatal(err)
	}
	offer, err := r.StepEngineOffer(ctx, FeatureStatus{Available: true}, SelectionEngine)
	if err != nil || offer.Reason != "" {
		t.Fatalf("offer = %+v, %v", offer, err)
	}
	if len(offer.Packages) != 2 || !slices.Contains(offer.Packages, fixtureApp) || !slices.Contains(offer.Packages, SelectionEngine) {
		t.Fatalf("packages = %v", offer.Packages)
	}
}

// The release catalog has no reviewed engine package for 0.8.0 yet, and a
// feature that cannot be added: either way the part is not offered.
func TestStepEngineOfferNamesWhyNot(t *testing.T) {
	ctx := context.Background()
	r := NewRunner(Journal{Path: filepath.Join(t.TempDir(), "plan.json")}, &fakeTransfer{})
	c := NewCatalog()
	r.Journal.catalogOverride = &c
	if plan, err := c.Plan([]AppID{SelectionEngine}); err == nil && !plan.Preparable {
		offer, err := r.StepEngineOffer(ctx, FeatureStatus{Available: true}, SelectionEngine)
		if err != nil || offer.Reason == "" {
			t.Fatalf("unpinned engine offer = %+v, %v", offer, err)
		}
	}
	r, _ = engineWorld(t)
	offer, err := r.StepEngineOffer(ctx, FeatureStatus{Reason: "Windows Installer cannot add the feature"}, SelectionEngine)
	if err != nil || offer.Reason != "Windows Installer cannot add the feature" {
		t.Fatalf("feature offer = %+v, %v", offer, err)
	}
}

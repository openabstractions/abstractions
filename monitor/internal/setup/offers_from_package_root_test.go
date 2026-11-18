package setup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// Setup's chat choices come from a package root beside the core: with the
// engine catalogue's copy of the offers emptied, the llama.cpp package root
// gives the same recommended plan and the same other plans. Linux reads the
// root as Windows does.
func TestOffersFromPackageRootOnLinux(t *testing.T) {
	priorRoots, priorCatalog := installedPackageRoots, engineCatalogJSON
	t.Cleanup(func() { installedPackageRoots, engineCatalogJSON = priorRoots, priorCatalog })
	installedPackageRoots = func() []product.InstalledPackage { return nil }
	want, wantOthers := CodingModelPlan(), OtherCodingModelPlans()
	if want.ID == "" || len(wantOthers) == 0 {
		t.Fatalf("the catalogue's copy gives no chat plans: %+v", want)
	}

	var catalog map[string]any
	if err := json.Unmarshal(priorCatalog(), &catalog); err != nil {
		t.Fatal(err)
	}
	for _, p := range catalog["packages"].([]any) {
		entry := p.(map[string]any)
		delete(entry, "offers")
		delete(entry, "recorded_identities")
	}
	emptied, err := json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	engineCatalogJSON = func() []byte { return emptied }
	if plan := CodingModelPlan(); plan.ID != "" {
		t.Fatalf("the emptied catalogue still gives a plan: %s", plan.Model)
	}

	engines := filepath.Join(t.TempDir(), "tools", "engines")
	root := filepath.Join(engines, "llamacpp")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join("..", "..", "..", "adopters", "llamacpp", "manifest")
	for _, name := range []string{"models.json", "oa-engine.json"} {
		raw, err := os.ReadFile(filepath.Join(source, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	installedPackageRoots = func() []product.InstalledPackage { return product.PackageRootsIn(engines) }

	got, others := CodingModelPlan(), OtherCodingModelPlans()
	if got.ID != want.ID || got.Title != want.Title || got.DownloadBytes != want.DownloadBytes {
		t.Fatalf("the package root's plan %s %q %d; the catalogue's %s %q %d", got.ID, got.Title, got.DownloadBytes, want.ID, want.Title, want.DownloadBytes)
	}
	if len(others) != len(wantOthers) {
		t.Fatalf("the package root gives %d other plans; the catalogue %d", len(others), len(wantOthers))
	}
	for i := range others {
		if others[i].ID != wantOthers[i].ID {
			t.Fatalf("other plan %d is %s; the catalogue's %s", i, others[i].Model, wantOthers[i].Model)
		}
	}
}

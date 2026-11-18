package product

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
)

// The PyTorch package's declaration comes from its manifest and offers
// as the installed package states them: the provider program in tools, the line serve --endpoint
// {endpoint}, its served contracts and every image offer.
func TestEngineDeclarationFromManifest(t *testing.T) {
	tools := filepath.Join("C:", "tools")
	priorFiles, priorRoots := installedOffersFiles, installedRoots
	t.Cleanup(func() { installedOffersFiles, installedRoots = priorFiles, priorRoots })
	installedOffersFiles = func(context.Context) ([]EngineOffersFile, error) { return nil, nil }
	installedRoots = func() []InstalledPackage {
		return []InstalledPackage{{ID: "pytorch", Models: PackageModels{Offers: CatalogEngineOffers("pytorch")}}}
	}
	d, ok := EngineDeclaration(t.Context(), "pytorch", tools)
	if !ok {
		t.Fatal("no declaration for the PyTorch package")
	}
	if d.Name != "pytorch-image" || d.Endpoint != "pytorch-image" || d.Program != filepath.Join(tools, "pytorchd.exe") {
		t.Fatalf("declaration %+v", d)
	}
	if !slices.Equal(d.Arguments, []string{"serve", "--endpoint", "{endpoint}"}) {
		t.Fatalf("arguments %v", d.Arguments)
	}
	if !slices.Equal(d.Contracts, []string{"abstraction.inference/image@1", "abstraction.storage/content-reader@1", "abstraction.storage/content-writer@1"}) {
		t.Fatalf("contracts %v", d.Contracts)
	}
	if !slices.Equal(d.Models, []string{"image:flux2-klein-4b-compact", "image:flux2-klein-4b", "image:z-image-turbo"}) {
		t.Fatalf("models %v", d.Models)
	}
	if !slices.Equal(d.Resources, []string{"card:0", "profile:image"}) {
		t.Fatalf("resources %v", d.Resources)
	}
	if got := EngineDeclarationModels(d, "image"); len(got) != 3 || got[0] != "flux2-klein-4b-compact" {
		t.Fatalf("image models %v", got)
	}
	if _, ok := EngineDeclaration(t.Context(), "no-such-package", tools); ok {
		t.Fatal("a package with no manifest has a declaration")
	}
}

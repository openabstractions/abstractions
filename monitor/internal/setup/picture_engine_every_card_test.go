package setup

import (
	"slices"
	"testing"

	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// Setup's last page names one picture engine on every graphics card, chosen
// from the card and the memory: Diffusers on a Strix Halo card with room for
// its recommended model, Lemonade on an NVIDIA or Intel card, on a card that
// cannot be read and on a Strix Halo computer with too little memory.
func TestEveryGraphicsCardGetsOnePictureEngine(t *testing.T) {
	offers := catalogImageOffers(string(PyTorch))
	if len(offers) == 0 {
		t.Fatal("the Diffusers package lists no picture model")
	}
	var weights int64
	for _, file := range offers[0].Files {
		weights += file.Artifact.Size
	}
	strix := []string{`PCI\VEN_1002&DEV_1586&SUBSYS_38291043&REV_C1`}
	nvidia := []string{`PCI\VEN_10DE&DEV_2684&SUBSYS_16F31043&REV_A1`}
	intel := []string{`PCI\VEN_8086&DEV_7D55&SUBSYS_0C341028&REV_08`}
	for _, tc := range []struct {
		name     string
		hardware []string
		memory   int64
		want     AppID
	}{
		{"AMD Strix Halo, 128 GB", strix, 128 << 30, PyTorch},
		{"AMD Strix Halo, memory unread", strix, 0, PyTorch},
		{"AMD Strix Halo, too little memory", strix, weights, SelectionEngine},
		{"NVIDIA", nvidia, 32 << 30, SelectionEngine},
		{"Intel", intel, 16 << 30, SelectionEngine},
		{"no card read", nil, 16 << 30, SelectionEngine},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldGraphics, oldMemory := machineGraphics, machineMemory
			t.Cleanup(func() { machineGraphics, machineMemory = oldGraphics, oldMemory })
			machineGraphics = func() ([]string, error) { return tc.hardware, nil }
			machineMemory = func() int64 { return tc.memory }
			if got := NewCatalog().RankedPictureEngine(); got != tc.want {
				t.Fatalf("picture engine = %q, want %q", got, tc.want)
			}
			if PictureHost(tc.want) == "" {
				t.Fatalf("%q registers no picture host", tc.want)
			}
		})
	}
}

// The page's Pictures row offers one recommended engine package on every
// graphics card, the one whose build fits the card; a package built only for
// another card's family is never offered.
func TestPicturesRowOnEveryGraphicsCard(t *testing.T) {
	packages := CatalogPackages()
	for _, families := range [][]string{{"gfx1151"}, graphicsOf([]string{`PCI\VEN_10DE&DEV_2684&SUBSYS_16F31043&REV_A1`}),
		graphicsOf([]string{`PCI\VEN_8086&DEV_7D55&SUBSYS_0C341028&REV_08`}), nil} {
		row, ok := ChoiceByID(ComposeChoices(ChoiceFacts{Fresh: true, Pool: 32 << 30, Packages: packages, Families: families}), ChoicePictures)
		if !ok {
			t.Fatalf("graphics %v: no Pictures row", families)
		}
		t.Logf("graphics %v: %s (%s)", families, row.Detail, row.Package)
		for _, pkg := range packages {
			if pkg.Name != row.Package {
				continue
			}
			if m, found := product.CatalogEnginePackage(pkg.Name); found && !slices.ContainsFunc(m.Builds, func(b engine.EngineBuild) bool {
				return len(b.Targets) == 0 || slices.ContainsFunc(b.Targets, func(t string) bool { return slices.Contains(families, t) })
			}) {
				t.Fatalf("graphics %v: the Pictures row offers %s, built for another card", families, pkg.Name)
			}
		}
	}
}

package setup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// pyTorchRowsGolden holds what the core's PyTorch table yielded before it
// left the core: Setup's picture rows with their plan IDs and journals, and
// the declaration 0.9.0 wrote for two installed sets, and the declaration
// Setup writes now (declaration_written).
const pyTorchRowsGolden = "testdata/offer-rows/pytorch.golden.json"

type goldenRow struct {
	PlanID      string `json:"plan_id"`
	Model       string `json:"model"`
	Title       string `json:"title"`
	Recommended bool   `json:"recommended"`
	Caption     string `json:"caption"`
	Journal     string `json:"journal"`
	Download    int64  `json:"download_bytes"`
}

func pyTorchRowsCapture(t *testing.T) []byte {
	t.Helper()
	// The rows are read with 0.9.0's approved journals in place, as an
	// update finds them.
	dir := t.TempDir()
	journal := Journal{Path: filepath.Join(dir, "setup.json")}
	for model, name := range map[string]string{"flux2-klein-4b-compact": "model-pytorch-compact.json",
		"flux2-klein-4b": "model-pytorch.json", "z-image-turbo": "model-pytorch-zimage.json"} {
		offer, _ := catalogOffer(string(PyTorch), model)
		plan, _ := recordedOfferPlan(PyTorch, offer)
		if err := os.WriteFile(filepath.Join(dir, name), journal090(plan), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var rows []goldenRow
	for _, offer := range PictureModelOffers(journal, PyTorch) {
		rows = append(rows, goldenRow{PlanID: offer.Plan.ID, Model: offer.Plan.Model, Title: offer.Plan.Title,
			Recommended: offer.Recommended, Caption: offer.ReviewCaption(),
			Journal: filepath.Base(PictureModelJournal(journal, offer.Plan)), Download: offer.Plan.DownloadBytes})
	}
	declaration := pyTorchDeclaration090("INPUTS", "ROOT", "STATE", "PROGRAM", "RUNTIME",
		[]string{"flux2-klein-4b-compact", "z-image-turbo"})
	for i, argument := range declaration.Declaration.Arguments {
		declaration.Declaration.Arguments[i] = filepath.ToSlash(argument)
	}
	written, _ := product.EngineDeclaration(t.Context(), string(PyTorch), "TOOLS")
	written.Program = filepath.ToSlash(written.Program)
	encoded, err := json.MarshalIndent(map[string]any{"rows": rows, "image_sets": pyTorchImageSets(),
		"declaration": declaration, "declaration_written": written}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(encoded, '\n')
}

func TestPyTorchTableRowsGolden(t *testing.T) {
	got := pyTorchRowsCapture(t)
	if os.Getenv("OA_WRITE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(pyTorchRowsGolden), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pyTorchRowsGolden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(pyTorchRowsGolden)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(got) {
		t.Fatalf("Setup rows differ from the golden capture:\n%s", got)
	}
}

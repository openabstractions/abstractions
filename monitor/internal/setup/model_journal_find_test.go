package setup

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// journal090 is a prepared model journal as 0.9.0 wrote it (ModelState at
// the 0.9.0 cut, cca2f3d2ef, monitor/internal/setup/model_controller.go).
func journal090(plan ModelPlan) []byte {
	effects := map[string]any{}
	for _, asset := range plan.Assets {
		effects[asset.ID] = map[string]any{"phase": Installed, "staged_path": asset.Path}
	}
	raw, _ := json.Marshal(map[string]any{"plan_id": plan.ID, "approved": true, "effects": effects,
		"provider_configured": true, "provider_configuring": false, "default_written": true})
	return raw
}

// A picture plan's journal is the one that records its plan ID, whatever
// its file name: 0.9.0's model-pytorch*.json journals keep their approvals,
// a renamed journal is still found, and a plan no journal records gets
// model-<model>.json.
func TestPictureJournalFoundByRecordedPlanID(t *testing.T) {
	dir := t.TempDir()
	journal := Journal{Path: filepath.Join(dir, "setup.json")}
	offers := PictureModelOffers(Journal{}, PyTorch)
	if len(offers) != 3 {
		t.Fatalf("PyTorch offers %d picture plans", len(offers))
	}
	names := map[string]string{
		"flux2-klein-4b-compact": "model-pytorch-compact.json",
		"flux2-klein-4b":         "model-pytorch.json",
		"z-image-turbo":          "model-old-zimage.json",
	}
	for _, offer := range offers {
		name := names[offer.Plan.Model]
		if err := os.WriteFile(filepath.Join(dir, name), journal090(offer.Plan), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "model-broken.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, offer := range offers {
		got := filepath.Base(PictureModelJournal(journal, offer.Plan))
		want := names[offer.Plan.Model]
		if got != want {
			t.Fatalf("%s: journal %s, want %s", offer.Plan.Model, got, want)
		}
		configured, err := PictureModelConfigured(context.Background(), journal, offer.Plan)
		if err != nil || !configured {
			t.Fatalf("%s lost its 0.9.0 approval: %v %v", offer.Plan.Model, configured, err)
		}
	}
	unseen := ModelPlan{ID: "unrecorded", Model: "example-set"}
	if got := filepath.Base(PictureModelJournal(journal, unseen)); got != "model-example-set.json" {
		t.Fatalf("a new plan's journal is %s", got)
	}
}

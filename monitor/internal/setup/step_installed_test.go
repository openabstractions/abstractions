package setup

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An app's picture request on an account that already serves a picture
// model makes that model the default without a question or a download.
func TestStepPictureRequestUsesTheServedModel(t *testing.T) {
	w := newStepWorld(t)
	f := newPictureFake(w)
	s := f.with(w, w.step())
	s.Owners.Pictures.Installed = func(context.Context) (string, error) { return "flux2-klein-4b-compact", nil }
	s.Requester = &StepRequester{App: "ComfyUI", Use: UseImage}
	outcome, err := s.Run(context.Background())
	if err != nil || outcome != stepAlreadySetUp || w.asked != 0 || f.chosen != "flux2-klein-4b-compact" || f.configures != 0 {
		t.Fatalf("run = %q, %v asked %d chosen %q configures %d", outcome, err, w.asked, f.chosen, f.configures)
	}
	if n := w.last(); n.Body != "flux2-klein-4b-compact is the default picture model on this account." {
		t.Fatalf("notice = %+v", n)
	}
	// With none served, the question is asked.
	s.Owners.Pictures.Installed = func(context.Context) (string, error) { return "", nil }
	w.answer = false
	if _, err := s.Run(context.Background()); err != nil || w.asked != 1 {
		t.Fatalf("asked %d, %v", w.asked, err)
	}
}

// The picture offer never builds a plan that changes a package another
// plan installed and owns: it names the reason and offers nothing.
func TestStepEngineOfferKeepsOwnedPackages(t *testing.T) {
	ctx := context.Background()
	c := fixtureCatalog()
	plan := mustPlan(t, c, SelectionEngine)
	path := filepath.Join(t.TempDir(), "plan.json")
	j := Journal{Path: path, catalogOverride: &c}
	if _, err := j.SavePlan(ctx, plan); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var state State
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	id := plan.Components[0].ID
	effect := state.Effects[id]
	effect.Phase, effect.ComponentRootKey = Installed, "owned-root"
	state.Effects[id] = effect
	if raw, err = json.Marshal(state); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	changed := fixtureCatalog()
	for i := range changed.Components {
		if changed.Components[i].ID == id && changed.Components[i].Artifact != nil {
			pin := *changed.Components[i].Artifact
			pin.SHA256 = strings.Repeat("e", 64)
			changed.Components[i].Artifact = &pin
		}
	}
	r := NewRunner(Journal{Path: path, catalogOverride: &changed}, nil)
	offer, err := r.StepEngineOffer(ctx, FeatureStatus{Available: true, Installed: true}, SelectionEngine)
	if err != nil || !strings.Contains(offer.Reason, "would replace the installed") {
		t.Fatalf("offer = %+v, %v", offer, err)
	}
}

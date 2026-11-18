package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// journalPreview is a prepared model journal as the 0.9.1 previews write it.
func journalPreview(plan ModelPlan) []byte {
	state := ModelState{PlanID: plan.ID, Approved: true, Effects: map[string]ModelEffect{}, ProviderConfigured: true, DefaultWritten: true}
	for _, asset := range plan.Assets {
		state.Effects[asset.ID] = ModelEffect{Phase: Installed, StagedPath: asset.Path}
	}
	raw, _ := json.Marshal(state)
	return raw
}

// An update keeps every approved picture journal of 0.9.0 and the previews:
// the offers resolve to the recorded plans, IDs included, the journals stay
// byte-equal and prepared, and no file is pending a download.
func TestRecordedPicturePlansSurviveUpdate(t *testing.T) {
	names := map[string]string{
		"flux2-klein-4b-compact": "model-pytorch-compact.json",
		"flux2-klein-4b":         "model-pytorch.json",
		"z-image-turbo":          "model-pytorch-zimage.json",
	}
	for form, write := range map[string]func(ModelPlan) []byte{"0.9.0": journal090, "preview": journalPreview} {
		t.Run(form, func(t *testing.T) {
			dir := t.TempDir()
			journal := Journal{Path: filepath.Join(dir, "plan.json")}
			recorded := map[string]ModelPlan{}
			for _, offer := range catalogImageOffers(string(PyTorch)) {
				plan, _ := recordedOfferPlan(PyTorch, offer)
				recorded[offer.Model] = plan
				if err := os.WriteFile(filepath.Join(dir, names[offer.Model]), write(plan), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			offers := PictureModelOffers(journal, PyTorch)
			if len(offers) != 3 {
				t.Fatalf("%d offers", len(offers))
			}
			for _, offer := range offers {
				want := recorded[offer.Plan.Model]
				if offer.Plan.ID != want.ID || offer.Plan.Name != want.Name {
					t.Fatalf("%s resolves to plan %.16s, recorded %.16s", offer.Plan.Model, offer.Plan.ID, want.ID)
				}
				path := filepath.Join(dir, names[offer.Plan.Model])
				before, _ := os.ReadFile(path)
				if got := PictureModelJournal(journal, offer.Plan); got != path {
					t.Fatalf("%s journal %s", offer.Plan.Model, got)
				}
				c := ModelController{Plan: &offer.Plan, JournalPath: path}
				state, err := c.load(context.Background())
				if err != nil || state.PlanID != want.ID || !state.Approved || !state.ProviderConfigured {
					t.Fatalf("%s lost its approval: %+v %v", offer.Plan.Model, state, err)
				}
				for _, asset := range offer.Plan.Assets {
					if state.Effects[asset.ID].Phase != Installed {
						t.Fatalf("%s file %s is %s", offer.Plan.Model, asset.ID, state.Effects[asset.ID].Phase)
					}
				}
				if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
					t.Fatalf("%s journal was rewritten", offer.Plan.Model)
				}
			}
		})
	}
}

// One differing digest makes the offer a new plan that is not approved.
func TestChangedDigestIsANewUnapprovedPlan(t *testing.T) {
	dir := t.TempDir()
	journal := Journal{Path: filepath.Join(dir, "plan.json")}
	offer, _ := catalogOffer(string(PyTorch), "flux2-klein-4b-compact")
	recorded, _ := recordedOfferPlan(PyTorch, offer)
	if err := os.WriteFile(filepath.Join(dir, "model-pytorch-compact.json"), journal090(recorded), 0o600); err != nil {
		t.Fatal(err)
	}
	changed := offer
	changed.Files = append(changed.Files[:0:0], offer.Files...)
	changed.Files[0].Artifact.Digest = "sha256:" + string(bytes.Repeat([]byte("0"), 64))
	plan := resolveOfferPlan(journal, PyTorch, changed)
	if plan.ID == recorded.ID {
		t.Fatal("a changed digest kept the recorded plan")
	}
	configured, err := PictureModelConfigured(context.Background(), journal, plan)
	if err != nil || configured {
		t.Fatalf("the changed plan counts as prepared: %v %v", configured, err)
	}
	if name := recordedModelJournal(dir, plan.ID); name != "" {
		t.Fatalf("the changed plan is recorded in %s", name)
	}
}

// An offer-only plan's ID covers engine, model, licence and files: a
// reworded title keeps it. An offer without terms or source page gives
// empty review texts beyond its licence name.
func TestOfferOnlyPlanIdentity(t *testing.T) {
	offer, _ := catalogOffer(string(PyTorch), "z-image-turbo")
	offer.Model = "example-set"
	plan := offerOnlyPlan(PyTorch, offer)
	retitled := offer
	retitled.Title = "Another title"
	if again := offerOnlyPlan(PyTorch, retitled); again.ID != plan.ID || again.Title != "Another title" {
		t.Fatalf("a new title changed the plan: %.16s %.16s", plan.ID, again.ID)
	}
	if plan.Source != "" || plan.LicenseText != offer.License {
		t.Fatalf("texts from an offer without terms or source page: %q %q", plan.Source, plan.LicenseText)
	}
	offer.Files = append(offer.Files[:0:0], offer.Files...)
	offer.Files[0].Artifact.Size++
	if offerOnlyPlan(PyTorch, offer).ID == plan.ID {
		t.Fatal("a changed file kept the plan ID")
	}
}

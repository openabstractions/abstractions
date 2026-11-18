package setup

import (
	"os"
	"strings"
	"testing"

	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// TestPyTorchOffersTheZImageItsProviderDeclares: Z-Image-Turbo is a model the
// PyTorch provider declares in its models.json (batch-2 ruling 2026-12-05
// item 5). Setup's picture offers for PyTorch carry it, file for file with
// the declared digests and sizes, and name no app.
func TestPyTorchOffersTheZImageItsProviderDeclares(t *testing.T) {
	raw, err := os.ReadFile(privateInput(t, "..", "..", "..", "openabstractions-flat", "abstraction-provider-pytorch", "go", "torch", "models.json"))
	if err != nil {
		t.Fatal(err)
	}
	declared, err := registrationwire.DecodeModelOffers(raw)
	if err != nil {
		t.Fatal(err)
	}
	var offer *registrationwire.ModelOffer
	for i := range declared.Offers {
		if declared.Offers[i].Model == "z-image-turbo" && declared.Offers[i].Engine == string(PyTorch) {
			offer = &declared.Offers[i]
		}
	}
	if offer == nil {
		t.Fatal("the PyTorch provider declares no Z-Image-Turbo")
	}
	var plan *ModelPlan
	for _, o := range PictureModelOffers(Journal{}, PyTorch) {
		if o.Plan.Model == offer.Model {
			p := o.Plan
			plan = &p
			if o.Recommended || o.caption != "Photorealistic" || strings.Contains(p.Title+p.Name, "ComfyUI") {
				t.Fatalf("Z-Image offer: recommended %v caption %q title %q name %q", o.Recommended, o.caption, p.Title, p.Name)
			}
		}
	}
	if plan == nil {
		t.Fatal("Setup's PyTorch picture offers lack Z-Image-Turbo")
	}
	if plan.Engine != PyTorch || plan.Title != offer.Title || len(plan.Assets) != len(offer.Files) {
		t.Fatalf("plan %q engine %q with %d files, declared %q with %d", plan.Title, plan.Engine, len(plan.Assets), offer.Title, len(offer.Files))
	}
	for _, file := range offer.Files {
		found := false
		for _, asset := range plan.Assets {
			if asset.Role == file.Role {
				found = asset.Download.SHA256 == strings.TrimPrefix(file.Artifact.Digest, "sha256:") && asset.Download.Bytes == file.Artifact.Size
			}
		}
		if !found {
			t.Fatalf("declared file %s (%s) differs from the offered plan", file.Role, file.Name)
		}
	}
	if got, engine, ok := FindPictureChoice(Journal{}, plan.ID); !ok || engine != PyTorch || got.ID != plan.ID {
		t.Fatalf("the Z-Image plan does not resolve to PyTorch: %v %q", ok, engine)
	}
}

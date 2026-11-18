package setup

import (
	"context"
	"slices"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// The two picture plan IDs a .24 journal records resolve from Lemonade's
// own models.json: a picked default and a download in flight are found, and
// Setup holds no picture spec of its own.
func TestRecordedPicturePlanIDsStillMatch(t *testing.T) {
	recorded := map[string]string{
		"user.Z-Image-Turbo":   "3f7db93ab9bc9076abcfd55d3ece366ab6d3c6564b3dbaee2e1b0372e1a035d8",
		"user.Qwen-Image-2512": "0b2c5837f855cf190f55b3956169deccaa8999bccc8d0f07babe4244824e9c5a",
	}
	identities := product.CatalogRecordedIdentities(string(SelectionEngine))
	for model := range recorded {
		if _, ok := identities[model]; !ok {
			t.Errorf("Lemonade's models.json records no identity for %s", model)
		}
	}
	choices := PictureModelChoices()
	archived := reviewedModelPlans()
	for model, id := range recorded {
		picked := slices.IndexFunc(choices, func(p ModelPlan) bool { return p.ID == id && p.Model == model })
		if picked < 0 {
			t.Errorf("the picked default %s (%s) is not among Setup's picture choices", model, id)
			continue
		}
		if !slices.ContainsFunc(archived, func(p ModelPlan) bool { return p.ID == id }) {
			t.Errorf("a download in flight of %s (%s) finds no plan", model, id)
		}
		if _, err := DefaultChoiceController(context.Background(), choices[picked]); err != nil && err.Error() == "unknown picture model plan" {
			t.Errorf("the picked default %s is unknown to its controller", model)
		}
	}
}

package setup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
)

// A display string never feeds an identity: the plan and model-plan IDs of
// a gfx1151 catalogue stay those recorded in planIdentities, so an owner's
// prepared Klein copies, journals and saved plans keep their identity when a
// person-facing word changes.
func TestPlanIdentitiesSurviveWordingChanges(t *testing.T) {
	old := machineGraphics
	t.Cleanup(func() { machineGraphics = old })
	machineGraphics = func() ([]string, error) { return []string{`PCI\VEN_1002&DEV_1586&SUBSYS_38291043&REV_C1`}, nil }
	c := catalogForTarget("windows", "amd64")
	got := map[string]string{}
	for _, selected := range [][]AppID{{PyTorch}} {
		plan, err := c.Plan(selected)
		if err != nil {
			t.Fatal(err)
		}
		got[fmt.Sprint(selected)] = plan.ID
		// A saved plan stays authorized (Journal.Authorize compares the whole
		// plan): its every field, words included, is what it was.
		raw, _ := json.Marshal(plan)
		sum := sha256.Sum256(raw)
		got["saved "+fmt.Sprint(selected)] = hex.EncodeToString(sum[:])
	}
	for _, offer := range catalogImageOffers(string(PyTorch)) {
		plan, _ := recordedOfferPlan(PyTorch, offer)
		got[plan.Title] = plan.ID
	}
	got["coding"] = CodingModelPlan().ID
	got["lemonade starter"] = ApprovedBF16Plan().ID
	for key, id := range planIdentities {
		if got[key] != id {
			t.Errorf("%s: identity %s, was %s", key, got[key], id)
		}
	}
	if len(got) != len(planIdentities) {
		t.Errorf("identities checked %v", got)
	}
}

// withoutLemonadePin is c with the Lemonade engine package back at its
// Pending literal, as the catalogue was before it offered the package.
func withoutSelectionProviderPin(c Catalog) Catalog {
	c.Components = slices.Clone(c.Components)
	for i := range c.Components {
		if c.Components[i].ID == "lemonade-engine" {
			c.Components[i].Artifact, c.Components[i].Pending = nil, "Not available in this release yet"
		}
	}
	return c
}

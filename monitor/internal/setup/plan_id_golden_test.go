package setup

import "testing"

// TestPictureModelPlanIDsStay pins every PyTorch offer's plan ID. A plan ID
// keys recorded approvals and prepared journals, so reading its inputs from
// another document must leave it byte-identical.
func TestPictureModelPlanIDsStay(t *testing.T) {
	for name, c := range map[string]struct {
		plan ModelPlan
		id   string
	}{
		"compact": {PyTorchModelPlan(), "fb55c30b3a2033b9d15f2c3b892110684189c0381cd33110532dc585736ef707"},
		"full":    {PyTorchFullModelPlan(), "efce852a5085946e4eb4d4f61e520b81e5dbb3bef8c5d3d042f39bb89e572553"},
		"z-image": {PyTorchZImageModelPlan(), "abe1df7d66d0f02cd06db171475efa8a2b2ac5627ae3910b5e350e8da3d049a5"},
	} {
		if c.plan.ID != c.id {
			t.Errorf("%s plan ID %s, recorded approvals hold %s", name, c.plan.ID, c.id)
		}
	}
}

package setup

import "testing"

// TestPictureModelPlanIDsStay pins the plan ID each PyTorch offer had when
// 0.9.0 and the previews approved it. The recorded identities rebuild those
// IDs byte for byte from the package's offers.
func TestPictureModelPlanIDsStay(t *testing.T) {
	for model, id := range map[string]string{
		"flux2-klein-4b-compact": "fb55c30b3a2033b9d15f2c3b892110684189c0381cd33110532dc585736ef707",
		"flux2-klein-4b":         "efce852a5085946e4eb4d4f61e520b81e5dbb3bef8c5d3d042f39bb89e572553",
		"z-image-turbo":          "abe1df7d66d0f02cd06db171475efa8a2b2ac5627ae3910b5e350e8da3d049a5",
	} {
		offer, ok := catalogOffer(string(PyTorch), model)
		if !ok {
			t.Fatalf("no offer of %s", model)
		}
		plan, ok := recordedOfferPlan(PyTorch, offer)
		if !ok || plan.ID != id {
			t.Errorf("%s plan ID %s, recorded approvals hold %s", model, plan.ID, id)
		}
	}
}

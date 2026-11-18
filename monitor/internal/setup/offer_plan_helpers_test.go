package setup

// testOfferPlan is the plan of the PyTorch package's offer of model, built
// from the offer alone as for an account with no model journals.
func testOfferPlan(model string) ModelPlan {
	plan, _ := PictureOfferPlan(Journal{}, PyTorch, model)
	return plan
}

// testRecordedPlan is the plan 0.9.0 and the previews recorded for the
// PyTorch package's offer of model.
func testRecordedPlan(model string) ModelPlan {
	offer, _ := catalogOffer(string(PyTorch), model)
	plan, _ := recordedOfferPlan(PyTorch, offer)
	return plan
}

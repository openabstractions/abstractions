package main

import "github.com/openabstractions/abstractions/monitor/internal/setup"

// pyTorchTestPlan is the plan of the PyTorch package's offer of model, built
// from the offer alone as for an account with no model journals.
func pyTorchTestPlan(model string) setup.ModelPlan {
	plan, _ := setup.PictureOfferPlan(setup.Journal{}, setup.PyTorch, model)
	return plan
}

// testPanelChoices is a panel whose picture offers resolve against no model
// journal.
func testPanelChoices() *servicePanel {
	return &servicePanel{setupJournal: &setup.Journal{}}
}

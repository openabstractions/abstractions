package setup

import (
	"testing"
)

// The catalog's current Lemonade pin is among install_pins.json's recorded
// windows/amd64 pins. The provider module's install-pins gate checks each
// recorded pin against its package table.
func TestTheCurrentSelectionProviderPinIsRecorded(t *testing.T) {
	pins, err := parseInstallPins(installPinsJSON)
	if err != nil {
		t.Fatal(err)
	}
	current := currentSelectionProviderPin(t)
	for _, pin := range pins {
		if pin.ComponentID == "lemonade-engine" && pin.Artifact == current {
			return
		}
	}
	t.Fatalf("install_pins.json does not record the catalog's current Lemonade pin %s", current.Version)
}

func currentSelectionProviderPin(t *testing.T) Artifact {
	t.Helper()
	for _, component := range catalogForTarget("windows", "amd64").Components {
		if component.ID == "lemonade-engine" && component.Artifact != nil {
			return *component.Artifact
		}
	}
	t.Fatal("the windows/amd64 catalog has no Lemonade pin")
	return Artifact{}
}

// The release catalog offers the Lemonade engine the core's lemonaded adapter
// runs on Windows x64: a Lemonade plan is preparable with its model step, the
// pin is the provider's own package, and other targets keep it pending.
func TestReleaseCatalogOffersTheSelectionProviderEngine(t *testing.T) {
	plan, err := catalogForTarget("windows", "amd64").Plan([]AppID{SelectionEngine})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Preparable || len(plan.Blockers) != 0 || len(plan.Components) != 1 || plan.Components[0].Artifact == nil ||
		len(plan.Configuration) != 1 || plan.Configuration[0].ID != ModelRequirement(SelectionEngine) {
		t.Fatalf("Windows x64 Lemonade plan: %+v", plan)
	}
	if *plan.Components[0].Artifact != currentSelectionProviderPin(t) {
		t.Fatalf("the offered Lemonade package is not the catalog's pin: %+v", plan.Components[0].Artifact)
	}
	other, err := catalogForTarget("linux", "amd64").Plan([]AppID{SelectionEngine})
	if err != nil {
		t.Fatal(err)
	}
	if other.Preparable || len(other.Blockers) != 1 || other.Blockers[0] != "lemonade-engine: Not available in this release yet" {
		t.Fatalf("Lemonade off Windows x64: %+v", other.Blockers)
	}
}

package setup

import "testing"

// The checked engine comes from the engine package declaration that names
// the provider-registration readiness check, and its sentences keep the
// engine's upstream title.
func TestCheckedEngineComesFromThePackageDeclaration(t *testing.T) {
	app, component, title := CheckedEngine()
	if app != TheNoise || component != "thenoise-engine" || title != "TheNoise" {
		t.Fatalf("checked engine = %q %q %q", app, component, title)
	}
	if !isCheckedEngine("thenoise-engine") || isCheckedEngine("pytorch-engine") || isCheckedEngine("") {
		t.Fatal("isCheckedEngine does not follow the declaration")
	}
	if got := errCheckedEngineOff.Error(); got != "TheNoise isn't ready." {
		t.Fatalf("errCheckedEngineOff = %q", got)
	}
}

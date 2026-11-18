package main

import (
	"strings"
	"testing"
)

// A versioned helper's generation is read from its registered name and its
// image's file name, with no list of helper names.
func TestAGenerationIsReadFromItsNameAndImage(t *testing.T) {
	digest := strings.Repeat("0123456789abcdef", 4)
	name := "pixel-helper-" + digest[:32]
	for program, want := range map[string]bool{
		"/Library/OpenAbstractions/integrations/pixel-helper/" + name:                                 true,
		"/Library/OpenAbstractions/integrations/pixel-helper/pixel-helper-" + digest:                  true,
		"/Library/OpenAbstractions/integrations/pixel-helper/pixel-helper-" + strings.Repeat("f", 64): false,
		"/Library/OpenAbstractions/integrations/pixel-helper/pixel-helper":                            false,
	} {
		if got := currentGeneration(name, program); got != want {
			t.Errorf("currentGeneration(%q, %q) = %v, want %v", name, program, got, want)
		}
	}
	if !currentGeneration("pixel-helper", "/opt/pixel-helper") || currentGeneration("pixel-helper", "/opt/pixel-helper-"+digest[:32]) {
		t.Error("an unversioned name matches only its own image")
	}
}

// A registration that is no receiver guards a word only through an honoured
// or pending agent_host: an unenrolled desktop app titled Pixel leaves the
// word to an enrolled helper titled Pixel, on every system.
func TestATitleGuardsAWordOnlyWithAnHonouredOrPendingHost(t *testing.T) {
	desktop := receiverWordFacts{titles: []string{"Pixel"}}
	if desktop.guards("pixel") {
		t.Error("an unenrolled desktop app's title guards its word")
	}
	if !(receiverWordFacts{titles: []string{"Pixel"}, honoured: true}).guards("Pixel") || !(receiverWordFacts{programs: []string{"pixel"}, pending: true}).guards("PIXEL") {
		t.Error("an honoured or pending host does not guard its words")
	}
}

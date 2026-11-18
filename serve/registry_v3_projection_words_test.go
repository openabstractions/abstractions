package main

import (
	"slices"
	"testing"

	inference "github.com/openabstractions/abstraction-inference/go"
)

// A registration's facet names a profile through its models alone. A server
// that named a profile and no model of it keeps the profile; one whose last
// model of the profile left, or that serves the profile no more, does not.
func TestAProviderWithoutModelsKeepsItsProfiles(t *testing.T) {
	recorded := func(models ...string) providerDeclaration {
		return providerDeclaration{Name: "words", Transport: transportNative, Contracts: []string{inference.EmbedContract, inference.SpeechContract},
			Resources: []string{"profile:embed", "profile:speech"}, Models: models}
	}
	facet := func(models ...string) providerDeclaration {
		d := recorded(models...)
		d.Resources = nil
		return d
	}
	if got := withFacetWords(recorded(), facet()).Resources; !slices.Equal(got, []string{"profile:embed", "profile:speech"}) {
		t.Fatalf("a server that named no model keeps %q", got)
	}
	if got := withFacetWords(recorded("embed:small"), facet()).Resources; !slices.Equal(got, []string{"profile:speech"}) {
		t.Fatalf("a server whose embed model left keeps %q", got)
	}
	silent := facet()
	silent.Contracts = []string{inference.EmbedContract}
	if got := withFacetWords(recorded(), silent).Resources; !slices.Equal(got, []string{"profile:embed"}) {
		t.Fatalf("a server that serves no speech keeps %q", got)
	}
}

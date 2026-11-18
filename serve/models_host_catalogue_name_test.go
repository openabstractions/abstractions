package main

import (
	"strings"
	"testing"

	routerclient "github.com/openabstractions/abstraction-router/go/abstraction/router"
)

// A digest-named download hosted without --as takes a name from what the
// catalogue states: its title, else its architecture and a digest prefix.
func TestCatalogueHostedNameFailsOpenWithoutASizeLabel(t *testing.T) {
	digest := strings.Repeat("ab", 32)
	o := routerclient.ModelObject{Store: "downloads", Object: digest, Name: digest + ".gguf", Architecture: "qwen3"}
	if got := catalogueHostedName(o.Name, routerclient.Family{Family: digest}, o); got != "qwen3-abababab" {
		t.Errorf("without a title: %q", got)
	}
	if got := catalogueHostedName(o.Name, routerclient.Family{Family: digest, Title: "Qwen3 0.6B"}, o); got != "Qwen3 0.6B" {
		t.Errorf("with a title: %q", got)
	}
	if got := catalogueHostedName("named.gguf", routerclient.Family{Family: digest}, o); got != "named.gguf" {
		t.Errorf("a plain name: %q", got)
	}
}

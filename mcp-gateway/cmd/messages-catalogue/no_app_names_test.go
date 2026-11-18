package main

import (
	"strings"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// The shipped catalogues are a helper's signed declarations: their texts
// name no app, and a model reads the generic receiver forms in them.
func TestShippedCataloguesNameNoApp(t *testing.T) {
	var words []string
	for _, e := range integrations.All() {
		words = append(words, e.Title)
		words = append(words, e.Labels...)
	}
	for _, surface := range []string{"messages", "agent", "asks"} {
		data, err := surfaceCatalogue(t.Context(), surface)
		if err != nil {
			t.Fatalf("%s: %v", surface, err)
		}
		text := strings.ToLower(string(data))
		for _, word := range words {
			if word != "" && strings.Contains(text, strings.ToLower(word)) {
				t.Errorf("the %s catalogue names %q", surface, word)
			}
		}
		if surface != "asks" && !strings.Contains(string(data), "these are agent applications, never look them up as models") {
			t.Errorf("the %s catalogue lost the agent-application sentence", surface)
		}
	}
}

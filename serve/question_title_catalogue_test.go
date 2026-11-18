package main

import (
	"slices"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// The look-alike names come from the catalogue data and hold every title the
// assistant connections had, and ComfyUI's from the release table. A
// protected name keeps its own title; any other name compares against it.
func TestQuestionTitleNamesHoldEveryConnectionTitle(t *testing.T) {
	others := catalogueTitles("editorapp")
	for _, party := range product.AgentConnectionParties() {
		if title := product.AgentConnectionTitle(party); !slices.Contains(others, title) {
			t.Errorf("the look-alike names lack %q: %q", title, others)
		}
	}
	if !slices.Contains(others, "ComfyUI") {
		t.Errorf("the look-alike names lack the release table's ComfyUI: %q", others)
	}
	if own := catalogueTitles("claude"); slices.Contains(own, "Claude") || !slices.Contains(own, "Codex") {
		t.Errorf("the protected name claude compares against %q", own)
	}
}

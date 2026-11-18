package main

import (
	"strings"
	"testing"
)

// Every Panel page that names an engine, the Models page and Activity
// among them, reads it through oaEngineName and the product titles this
// script carries. A recipe fact names the engine by its ID, so the ID
// pytorch must read as the engine's name.
func TestEngineFactIDReadsByEngineName(t *testing.T) {
	if !strings.Contains(panelProductTitleScript, `"pytorch":"Diffusers Image"`) {
		t.Fatalf("the Panel's titles do not name the engine ID pytorch: %s", panelProductTitleScript)
	}
}

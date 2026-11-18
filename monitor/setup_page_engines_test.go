package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// The Setup page's script read these words from its own source before the
// state carried them; the state now gives the same engines in the same order.
func TestSetupPageEnginesMatchTheScriptsFormerLists(t *testing.T) {
	data, err := json.Marshal(setupPanelStatus{})
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		Engines struct {
			Features []string `json:"features"`
			Pictures []string `json:"pictures"`
			Starter  string   `json:"starter"`
		} `json:"engines"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	if want := []string{"lemonade", "thenoise", "pytorch"}; !reflect.DeepEqual(state.Engines.Features, want) {
		t.Fatalf("feature engines %v, the script had %v", state.Engines.Features, want)
	}
	if want := []string{"lemonade", "pytorch"}; !reflect.DeepEqual(state.Engines.Pictures, want) {
		t.Fatalf("picture engines %v, the script had %v", state.Engines.Pictures, want)
	}
	if state.Engines.Starter != "lemonade" {
		t.Fatalf("starter picture engine %q, the script had lemonade", state.Engines.Starter)
	}
	const former = `const setupPublishers={"openabstractions":"OpenAbstractions","lemonade-sdk":"Lemonade SDK","black-forest-labs":"Black Forest Labs","comfy-org":"Comfy Org","unsloth":"Unsloth","tongyi-mai":"Tongyi Lab","ggml-org":"ggml.ai","qwen":"Qwen"};`
	if !strings.Contains(setupPage, former) {
		t.Fatal("the page's publisher titles changed")
	}
}

//go:build windows

package main

import (
	"slices"
	"testing"
)

// The adopter plug table gives each adopter's test image and the contract
// environment its Host reads, with the mark that the plug names its own
// programs.
func TestAdopterPlugsGiveImageAndContractEnv(t *testing.T) {
	if plugImages["oa-claude-integration"] != "oa-claude-integration.test.exe" || !examplePlug(editorBase) {
		t.Fatalf("plug images = %v", plugImages)
	}
	got := plugContractEnv("oa-claude-integration", `C:\bin\claude.exe`, `C:\work\c`)
	want := []string{plugOwnNamesVariable + "=1", `OA_TEST_CLAUDE_CONTRACT=C:\bin\claude.exe`, `OA_TEST_CLAUDE_HOLD=C:\work\c`}
	if !slices.Equal(got, want) {
		t.Fatalf("contract env = %v, want %v", got, want)
	}
	if env := plugContractEnv(plugBase, "p", "d"); env != nil {
		t.Fatalf("the reference plug has contract env %v", env)
	}
}

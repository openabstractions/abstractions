package setup

import (
	"errors"
	"testing"
)

// A step stopped by a missing chat engine package tells the person what chat
// needs, in the sentence the failure carries, and where to try again.
func TestEngineMissingStopsTheStepWithItsSentence(t *testing.T) {
	sentence := EngineNotDownloaded(NeedChat, "OpenAbstractions for llama.cpp", "75 MB")
	if sentence != "Chat needs OpenAbstractions for llama.cpp (75 MB), and it could not be downloaded." {
		t.Fatalf("sentence %q", sentence)
	}
	err := atStage(stageHost, &EngineMissing{Sentence: sentence, Cause: ErrNotPublished})
	n := SetupStep{}.failureNotice(err, StepTitles{Chat: "OpenCode"})
	if n.Body != sentence+" "+openModels || !errors.Is(err, ErrNotPublished) {
		t.Fatalf("notice %+v", n)
	}
	if _, ok := CatalogEnginePackage("llama.cpp-vulkan", "llama-b13171-oa.3-win-vulkan-x64.zip"); !ok {
		t.Fatal("the catalogue copy lists no chat engine package")
	}
}

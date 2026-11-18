package main

import (
	"os"
	"strings"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// Both manifests the fixture builds with decode as applications@3 with
// their five requests, every one with words for the question.
func TestQuestionAppManifestDecodes(t *testing.T) {
	for path, name := range map[string]string{"application-manifest.json": "question-fixture", "two/application-manifest.json": "question-fixture-two"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		m, err := registration.DecodeManifest(raw)
		if err != nil {
			t.Fatal(path, err)
		}
		if m.Version != "applications@3" || m.Name != name || len(m.Requests) != 5 {
			t.Fatalf("%s: %s %s %d requests", path, m.Version, m.Name, len(m.Requests))
		}
		var said strings.Builder
		if err := printWords(path, &said); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(said.String(), "abstraction.") {
			t.Fatalf("%s: a request has no words: %s", path, said.String())
		}
	}
}

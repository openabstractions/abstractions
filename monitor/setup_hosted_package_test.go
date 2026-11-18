package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Setup's hosted check runs over the answer `models hosts --json` gives for
// an installed package's record, as serve's
// TestSetupHostedCheckPassesOnAPackageRecord holds it: the model Setup
// hosted with --content is found by store, object, name and its pin with
// the catalogue size.
func TestSetupHostedCheckReadsAPackageRecord(t *testing.T) {
	answer, err := os.ReadFile(filepath.Join("testdata", "package-models-hosts.json"))
	if err != nil {
		t.Fatal(err)
	}
	p := newTestPanel(t)
	p.modelHostOA = func(_ context.Context, args ...string) ([]byte, error) {
		if !slices.Equal(args[:2], []string{"models", "hosts"}) {
			t.Fatalf("Setup's check ran %q", args)
		}
		return answer, nil
	}
	const pin = "sha256:f471cd0986419792f35f7f8459f710490375c91eec7960a3a72bbde8fd50b88b:36078191840"
	if found, err := p.stepHostedContent(t.Context(), "downloads", "obj-coding.gguf", "coding", pin); err != nil || !found {
		t.Fatalf("Setup's check did not find the hosted model: %v %v", found, err)
	}
	if found, _ := p.stepHostedContent(t.Context(), "downloads", "obj-coding.gguf", "coding", "sha256:f471cd0986419792f35f7f8459f710490375c91eec7960a3a72bbde8fd50b88b"); found {
		t.Fatal("a pin without its size matched")
	}
}

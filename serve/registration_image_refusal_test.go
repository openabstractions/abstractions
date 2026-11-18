package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/openabstractions/abstraction-identity/fileid"
)

// A Mac bundle without a trusted signature keeps signed_source, its true cause.
func TestMacUnsignedBundleAnswersSignedSource(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS bundles")
	}
	plug := filepath.Join(t.TempDir(), "plug")
	if err := os.WriteFile(plug, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := oasetup.OpenSignedApplicationManifest(t.Context(), fileid.Self, plug)
	if err == nil {
		t.Fatal("an unsigned bundle opened")
	}
	if got := registrationImageRefusal(t.Context(), plug, err); got != "signed_source" {
		t.Fatalf("an unsigned bundle answers %q", got)
	}
}

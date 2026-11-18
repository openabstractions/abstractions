package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/openabstractions/abstraction-identity/fileid"
)

// A Linux plug in the developer's own folder is refused with the true cause,
// untrusted_path; any other refused image answers signed_source.
func TestLinuxPlugInHomeFolderAnswersUntrustedPath(t *testing.T) {
	if got := registrationImageRefusal(t.Context(), "/home/dev/plug", fmt.Errorf("open: %w", errUntrustedImagePath)); got != "untrusted_path" {
		t.Fatalf("untrusted path answers %q", got)
	}
	if got := registrationImageRefusal(t.Context(), "/x/plug", errors.New("no signature")); got != "signed_source" {
		t.Fatalf("an unsigned image answers %q", got)
	}
}

// A real Linux plug in the test's own temporary folder is refused as
// untrusted_path when the runtime opens it.
func TestLinuxPlugOpenedFromAUserFolderAnswersUntrustedPath(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux plug folders")
	}
	plug := filepath.Join(t.TempDir(), "plug")
	if err := os.WriteFile(plug, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := openSignedApplicationManifest(t.Context(), fileid.Self, plug)
	if got := registrationImageRefusal(t.Context(), plug, err); got != "untrusted_path" {
		t.Fatalf("a plug in a user folder answers %q (%v)", got, err)
	}
}

// A Mac bundle without a trusted signature keeps signed_source, its true cause.
func TestMacUnsignedBundleAnswersSignedSource(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS bundles")
	}
	plug := filepath.Join(t.TempDir(), "plug")
	if err := os.WriteFile(plug, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := openSignedApplicationManifest(t.Context(), fileid.Self, plug)
	if err == nil {
		t.Fatal("an unsigned bundle opened")
	}
	if got := registrationImageRefusal(t.Context(), plug, err); got != "signed_source" {
		t.Fatalf("an unsigned bundle answers %q", got)
	}
}

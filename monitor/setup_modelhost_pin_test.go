package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
)

// 0.9.0 pins OA's own llama.cpp build, whose archive has no download
// address. The Presenter's start duty after an upgrade (reconcileModelHost)
// and every ModelHost Setup operation read the pin `modelhostd engine pin
// --json` prints; Setup refused it, the hosted models stayed declared on the
// 0.8.1 engine folder, and the upgrade check waited for its run deadline.
func TestSetupReadsTheInstalledModelHostPin(t *testing.T) {
	pin, ok := modelhost.PinnedEngine("windows", "amd64")
	if !ok {
		t.Fatal("no llama.cpp release is pinned for windows/amd64")
	}
	var printed bytes.Buffer
	if err := json.NewEncoder(&printed).Encode(pin.Info()); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(t.TempDir(), "Local")
	got, err := parseModelHostPin(printed.Bytes(), cache)
	if err != nil {
		t.Fatalf("Setup refused the installed pin %s: %v", printed.String(), err)
	}
	if got.Release != pin.Release || got.Program != pin.Program || got.URL != pin.ArchiveURL ||
		got.Bundle != (modelHostBundlePin{Name: pin.Bundle.Name, Size: pin.Bundle.Size, SHA256: pin.Bundle.SHA256}) ||
		got.EngineDir != filepath.Join(cache, "OpenAbstractions", "engines", "llama.cpp-"+pin.Release) {
		t.Fatalf("parsed pin %+v from %s", got, printed.String())
	}
	if approval := modelHostEngineApproval(got); strings.Contains(approval, "(;") || strings.Contains(approval, "( ") {
		t.Fatalf("approval names an empty address: %q", approval)
	}
}

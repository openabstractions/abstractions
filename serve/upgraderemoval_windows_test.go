package main

import (
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A removal writes removal.json beside the exclusion; start then refuses with
// exit status 1, the upgrade phrase older SDKs match and the removal clause,
// and exclusion.json decodes with the published strict decoder.
func TestRemovalShowsItsOwnSentence(t *testing.T) {
	x := newTestExclusion(t)
	holder := oasetup.ProcessIdentity{PID: 4321, Created: 99, Image: `C:\Windows\System32\msiexec.exe`}
	x.alive[holder.PID] = true
	folder := filepath.Join(x.dir, "OpenAbstractions")
	// The removal record goes through the installed atomic writer.
	native := x.env
	native.WriteContext = oasetup.WriteExclusionFileContext
	if err := os.MkdirAll(filepath.Join(x.dir, "user"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := native.WriteRemoval(t.Context(), "user", holder); err != nil {
		t.Fatal(err)
	}
	if err := x.env.Begin("user", []string{folder}, holder); err != nil {
		t.Fatal(err)
	}
	refusal := oasetup.UpgradeRefusal(x.env.Refusal(filepath.Join(folder, "openabstractions.exe")))
	var exit *oasetup.ExitError
	if !errors.As(refusal, &exit) || exit.Code != 1 {
		t.Fatalf("start refusal = %v, want exit status 1", refusal)
	}
	detail := refusal.Error()
	if !strings.Contains(detail, "an upgrade of this installation is in progress") || !strings.Contains(detail, "the installer is removing this installation") {
		t.Fatalf("start says %q", detail)
	}
	data, readErr := os.ReadFile(filepath.Join(x.dir, "user", "exclusion.json"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	record, decodeErr := oasetup.DecodeExclusion(data)
	if decodeErr != nil || record.Version != 1 || record.Installer != holder {
		t.Fatalf("exclusion.json under the published decoder: %+v, %v", record, decodeErr)
	}
	if _, err := os.Stat(filepath.Join(x.dir, "user", "removal.json")); err != nil {
		t.Fatal(err)
	}
	// end-upgrade removes the record with the exclusion, and an update keeps
	// today's sentence.
	if _, err := x.env.RemoveContext(t.Context(), "user"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(x.dir, "user", "removal.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("removal.json after end-upgrade: %v", err)
	}
	if err := x.env.Begin("user", []string{folder}, holder); err != nil {
		t.Fatal(err)
	}
	if detail := x.env.Refusal(filepath.Join(folder, "openabstractions.exe")).Error(); strings.Contains(detail, "removing") {
		t.Fatalf("an update says %q", detail)
	}
	// A removal record that cannot be removed ends no installer step.
	if err := os.MkdirAll(filepath.Join(x.dir, "user", "removal.json", "kept"), 0o700); err != nil {
		t.Fatal(err)
	}
	notes, err := x.env.RemoveContext(t.Context(), "user")
	if err != nil || !strings.Contains(strings.Join(notes, "\n"), "could not remove removal record") {
		t.Fatalf("end-upgrade with a removal record in the way: %q, %v", notes, err)
	}
}

package main

import (
	"bytes"
	"encoding/json"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpgradePackageProgramsRequiresExactSortedEntries(t *testing.T) {
	const console = "openabstractions.exe"
	const supervisor = "openabstractionsw.exe"
	const panel = "Abstraction Panel.exe"
	digest := "sha256:" + strings.Repeat("a", 64)
	programs := panel + "=" + digest + "|" + console + "=" + digest + "|" + supervisor + "=" + digest
	want := map[string]string{panel: digest, console: digest, supervisor: digest}
	got, err := oasetup.ParseUpgradePackagePrograms(programs)
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("read package program list: %+v, %v", got, err)
	}

	for name, input := range map[string]string{
		"empty":       "",
		"too large":   strings.Repeat("x", 4097),
		"too many":    programs + strings.Repeat("|"+supervisor+"="+digest, 13),
		"unsorted":    console + "=" + digest + "|" + panel + "=" + digest,
		"duplicate":   console + "=" + digest + "|" + console + "=" + digest,
		"name case":   "OpenAbstractions.exe=" + digest,
		"unknown":     "foreign.exe=" + digest,
		"path":        "tools/" + console + "=" + digest,
		"digest case": console + "=" + strings.ToUpper(digest),
		"digest size": console + "=" + digest[:len(digest)-1],
		"extra field": console + "=" + digest + "=",
		"extra entry": programs + "|",
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := oasetup.ParseUpgradePackagePrograms(input); err == nil || got != nil {
				t.Fatalf("invalid package program list read as %+v, %v", got, err)
			}
		})
	}
}

func TestReadUpgradePredecessorProgramsBindsPackageAndPlatform(t *testing.T) {
	const console = "openabstractions.exe"
	const amd64, arm64 = "windows-x64", "windows-arm64"
	previewMSI := strings.Repeat("a", 64)
	stableMSI := strings.Repeat("b", 64)
	previewProgram := "sha256:" + strings.Repeat("c", 64)
	stableProgram := "sha256:" + strings.Repeat("d", 64)
	preview := oasetup.UpgradePredecessorProgram{
		Version: "5.4.3-preview.20260103.1", Platform: amd64, MSI: previewMSI, Name: console, Digest: previewProgram,
	}
	stable := oasetup.UpgradePredecessorProgram{
		Version: "4.0.1", Platform: arm64, MSI: stableMSI, Name: console, Digest: stableProgram,
	}
	encode := func(rows ...oasetup.UpgradePredecessorProgram) []byte {
		t.Helper()
		data, err := json.MarshalIndent(rows, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		return append(data, '\n')
	}
	canonical := encode(preview, stable)
	got, err := oasetup.ReadUpgradePredecessorPrograms(canonical, amd64)
	if err != nil || len(got[console]) != 1 {
		t.Fatalf("read x64 predecessor origins: %+v, %v", got, err)
	}
	if _, ok := got[console][previewProgram]; !ok {
		t.Fatal("the x64 predecessor did not own its exact digest")
	}
	if _, err := oasetup.ReadUpgradePredecessorPrograms(encode(preview), arm64); err == nil {
		t.Fatal("accepted an earlier package for a different platform")
	}
	wrongMSI := preview
	wrongMSI.MSI, wrongMSI.Name = stableMSI, "openabstractionsw.exe"
	wrongProgram := preview
	wrongProgram.Name = "foreign.exe"
	for name, data := range map[string][]byte{
		"two MSIs for a package":    encode(preview, wrongMSI),
		"repeated program":          encode(preview, preview),
		"foreign program":           encode(wrongProgram),
		"foreign property":          bytes.Replace(canonical, []byte(`"digest":`), []byte(`"extra": 1, "digest":`), 1),
		"duplicate field":           bytes.Replace(canonical, []byte(`"version":`), []byte(`"version": "0.7.0", "version":`), 1),
		"trailing additional value": append(bytes.Clone(canonical), '{', '}'),
	} {
		t.Run(name, func(t *testing.T) {
			if result, err := oasetup.ReadUpgradePredecessorPrograms(data, amd64); err == nil || result != nil {
				t.Fatalf("invalid predecessor roster read as %+v, %v", result, err)
			}
		})
	}
}

func TestEmbeddedUpgradePredecessorTableIsTheReviewedFile(t *testing.T) {
	reviewed, err := os.ReadFile(filepath.Join("internal", "oasetup", "upgrade_predecessors.json"))
	if err != nil || !bytes.Equal(reviewed, oasetup.EmbeddedUpgradePredecessorPrograms) {
		t.Fatalf("embedded predecessor table differs from serve/internal/oasetup/upgrade_predecessors.json: %v", err)
	}
	if _, err := oasetup.CurrentUpgradePredecessorPrograms(); err != nil {
		t.Fatalf("embedded predecessor table: %v", err)
	}
}

// The roster names published releases only. The update from 0.9.0 keeps its
// Panel and chat helper open by these rows; a preview's update stops them.
func TestEmbeddedPredecessorRosterHoldsPublishedReleasesOnly(t *testing.T) {
	var rows []oasetup.UpgradePredecessorProgram
	if err := json.Unmarshal(oasetup.EmbeddedUpgradePredecessorPrograms, &rows); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if strings.Contains(row.Version, "-preview.") {
			t.Fatalf("the predecessor roster names the preview %s", row.Version)
		}
	}
	origins, err := oasetup.ReadUpgradePredecessorPrograms(oasetup.EmbeddedUpgradePredecessorPrograms, "windows-x64")
	if err != nil {
		t.Fatal(err)
	}
	const published = "sha256:012fab3a0433bbe05b2a8400224e49c981efae1bd8732ba227c7a86278c8e7ce"
	if _, ok := origins["openabstractions.exe"][published]; !ok {
		t.Fatal("the openabstractions.exe of 0.9.0 cannot be moved aside by its update")
	}
}

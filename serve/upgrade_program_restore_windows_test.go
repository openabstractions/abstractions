package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"strings"
	"testing"
)

// A preview-to-preview rollback restores a preview that the published roster
// does not list; the recorded installed digest lets its restart pass the proof.
func TestRollbackRestartAcceptsTheRecordedInstalledPreview(t *testing.T) {
	tools, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer tools.Close()
	image, err := os.Create(tools.Name() + `\` + oasetup.UpgradeConsoleProgram)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = image.WriteString("installed preview")
	_ = image.Close()
	first, proof, err := oasetup.OpenUpgradeProgramImage(tools, oasetup.UpgradeConsoleProgram, "user", false)
	if err != nil {
		t.Fatal(err)
	}
	_ = first.Close()
	programs := map[string]string{oasetup.UpgradeConsoleProgram: "sha256:" + strings.Repeat("a", 64)}
	earlier, err := oasetup.CurrentUpgradePredecessorPrograms()
	if err != nil {
		t.Fatal(err)
	}
	if held, err := oasetup.RequireHeldUpgradeProgram(tools, oasetup.UpgradeConsoleProgram, "user", programs, earlier); err == nil {
		_ = held.File.Close()
		t.Fatal("an unlisted preview passed without a record")
	}
	record := []byte(`{"version":1,"programs":{"` + oasetup.UpgradeConsoleProgram + `":["` + proof.Digest + `"]}}`)
	held, err := oasetup.RequireHeldUpgradeProgram(tools, oasetup.UpgradeConsoleProgram, "user", programs, oasetup.MergeRestorablePrograms(record, earlier))
	if err != nil {
		t.Fatalf("the recorded installed preview was refused: %v", err)
	}
	_ = held.File.Close()
}

// A record this account could have written adds no digest, as the machine
// record lives where only SYSTEM and Administrators write.
func TestRollbackRestartIgnoresARecordAnotherAccountCanWrite(t *testing.T) {
	earlier, err := oasetup.CurrentUpgradePredecessorPrograms()
	if err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("b", 64)
	path := t.TempDir() + `\restorable-programs.json`
	record := `{"version":1,"programs":{"` + oasetup.UpgradeConsoleProgram + `":["` + digest + `"]}}`
	if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, admitted := oasetup.ReadRestorablePrograms(path, earlier)[oasetup.UpgradeConsoleProgram][digest]; admitted {
		t.Fatal("a record in a folder this account controls admitted a digest")
	}
}

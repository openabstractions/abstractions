package main

import (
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
	image, err := os.Create(tools.Name() + `\` + upgradeConsoleProgram)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = image.WriteString("installed preview")
	_ = image.Close()
	first, proof, err := openUpgradeProgramImage(tools, upgradeConsoleProgram, "user", false)
	if err != nil {
		t.Fatal(err)
	}
	_ = first.Close()
	programs := map[string]string{upgradeConsoleProgram: "sha256:" + strings.Repeat("a", 64)}
	earlier, err := currentUpgradePredecessorPrograms()
	if err != nil {
		t.Fatal(err)
	}
	if held, err := requireHeldUpgradeProgram(tools, upgradeConsoleProgram, "user", programs, earlier); err == nil {
		_ = held.file.Close()
		t.Fatal("an unlisted preview passed without a record")
	}
	record := []byte(`{"version":1,"programs":{"` + upgradeConsoleProgram + `":["` + proof.Digest + `"]}}`)
	held, err := requireHeldUpgradeProgram(tools, upgradeConsoleProgram, "user", programs, mergeRestorablePrograms(record, earlier))
	if err != nil {
		t.Fatalf("the recorded installed preview was refused: %v", err)
	}
	_ = held.file.Close()
}

// A record this account could have written adds no digest, as the machine
// record lives where only SYSTEM and Administrators write.
func TestRollbackRestartIgnoresARecordAnotherAccountCanWrite(t *testing.T) {
	earlier, err := currentUpgradePredecessorPrograms()
	if err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("b", 64)
	path := t.TempDir() + `\restorable-programs.json`
	record := `{"version":1,"programs":{"` + upgradeConsoleProgram + `":["` + digest + `"]}}`
	if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, admitted := readRestorablePrograms(path, earlier)[upgradeConsoleProgram][digest]; admitted {
		t.Fatal("a record in a folder this account controls admitted a digest")
	}
}
